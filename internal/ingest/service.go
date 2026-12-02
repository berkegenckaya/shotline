package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/units"
)

// Business errors. Handlers translate them to HTTP status codes; the
// service itself knows nothing about HTTP.
var (
	ErrSessionNotFound = errors.New("session not found")
	ErrSessionClosed   = errors.New("session is closed")
	ErrDuplicateSeq    = errors.New("a shot with this seq already exists in the session")
	ErrKeyReused       = errors.New("idempotency key was already used with a different request")
)

// Service records sessions and shots.
type Service struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewService returns a Service backed by pool.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, now: time.Now}
}

// FindDevice implements auth.DeviceFinder.
func (s *Service) FindDevice(ctx context.Context, keyHash []byte) (auth.Device, error) {
	row, err := db.New(s.pool).GetActiveDeviceByKeyHash(ctx, keyHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Device{}, auth.ErrUnknownKey
	}
	if err != nil {
		return auth.Device{}, err
	}
	return auth.Device{ID: row.ID, AthleteID: row.AthleteID}, nil
}

// Response is what a handler sends back: a status and a JSON body.
// Replayed is true when it came from the idempotency store.
type Response struct {
	Status   int
	Body     []byte
	Replayed bool
}

// Idem identifies one logical request for idempotency purposes.
type Idem struct {
	Key         string // empty: request is not idempotent
	RequestHash []byte
}

// StartSession opens a new session for the calling device.
func (s *Service) StartSession(ctx context.Context, dev auth.Device, idem Idem) (Response, error) {
	return s.inTx(ctx, dev, idem, func(q *db.Queries) (int, any, error) {
		sess, err := q.CreateSession(ctx, db.CreateSessionParams{AthleteID: dev.AthleteID, DeviceID: dev.ID})
		if err != nil {
			return 0, nil, fmt.Errorf("create session: %w", err)
		}
		return http.StatusCreated, sess, nil
	})
}

// RecordShot stores a shot and, in the same transaction, the ShotRecorded
// event. Either both are committed or neither is: that is the outbox pattern.
func (s *Service) RecordShot(ctx context.Context, dev auth.Device, sessionID uuid.UUID, req ShotRequest, idem Idem) (Response, error) {
	return s.inTx(ctx, dev, idem, func(q *db.Queries) (int, any, error) {
		sess, err := lockSession(ctx, q, sessionID, dev.ID)
		if err != nil {
			return 0, nil, err
		}
		if sess.Status == "closed" {
			return 0, nil, ErrSessionClosed
		}

		var clubSpeed *float64
		if req.ClubSpeedMph != nil {
			v := units.MphToMps(*req.ClubSpeedMph)
			clubSpeed = &v
		}
		shot, err := q.InsertShot(ctx, db.InsertShotParams{
			SessionID:          sess.ID,
			AthleteID:          sess.AthleteID,
			Seq:                req.Seq,
			Club:               req.Club,
			BallSpeedMps:       units.MphToMps(req.BallSpeedMph),
			ClubSpeedMps:       clubSpeed,
			LaunchAngleDeg:     req.LaunchAngleDeg,
			LaunchDirectionDeg: req.LaunchDirectionDeg,
			SpinRpm:            req.SpinRpm,
			SpinAxisDeg:        req.SpinAxisDeg,
			CapturedAt:         req.CapturedAt,
		})
		if isUniqueViolation(err, "shots_session_id_seq_key") {
			return 0, nil, ErrDuplicateSeq
		}
		if err != nil {
			return 0, nil, fmt.Errorf("insert shot: %w", err)
		}

		evt := events.ShotRecorded{
			EventID:            uuid.New(),
			OccurredAt:         s.now().UTC(),
			ShotID:             shot.ID,
			SessionID:          shot.SessionID,
			AthleteID:          shot.AthleteID,
			Seq:                shot.Seq,
			Club:               shot.Club,
			BallSpeedMps:       shot.BallSpeedMps,
			ClubSpeedMps:       shot.ClubSpeedMps,
			LaunchAngleDeg:     shot.LaunchAngleDeg,
			LaunchDirectionDeg: shot.LaunchDirectionDeg,
			SpinRpm:            shot.SpinRpm,
			SpinAxisDeg:        shot.SpinAxisDeg,
			CapturedAt:         shot.CapturedAt,
		}
		if err := enqueue(ctx, q, events.TopicShotRecorded, sess.ID, evt.EventID, evt); err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, shot, nil
	})
}

// CloseSession ends a session and emits SessionClosed. Closing an already
// closed session succeeds without emitting a second event.
func (s *Service) CloseSession(ctx context.Context, dev auth.Device, sessionID uuid.UUID, idem Idem) (Response, error) {
	return s.inTx(ctx, dev, idem, func(q *db.Queries) (int, any, error) {
		sess, err := lockSession(ctx, q, sessionID, dev.ID)
		if err != nil {
			return 0, nil, err
		}
		if sess.Status == "closed" {
			return http.StatusOK, sess, nil
		}
		closed, err := q.CloseSession(ctx, sess.ID)
		if err != nil {
			return 0, nil, fmt.Errorf("close session: %w", err)
		}
		count, err := q.CountShotsInSession(ctx, sess.ID)
		if err != nil {
			return 0, nil, fmt.Errorf("count shots: %w", err)
		}
		evt := events.SessionClosed{
			EventID:    uuid.New(),
			OccurredAt: s.now().UTC(),
			SessionID:  sess.ID,
			AthleteID:  sess.AthleteID,
			ShotCount:  count,
		}
		if err := enqueue(ctx, q, events.TopicSessionClosed, sess.ID, evt.EventID, evt); err != nil {
			return 0, nil, err
		}
		return http.StatusOK, closed, nil
	})
}

// inTx runs fn in a transaction, wrapped in idempotency handling:
//
//  1. take an advisory lock on (device, key) so concurrent retries queue up
//  2. if a response is stored for the key, return it (or reject a different body)
//  3. otherwise run fn, store its response under the key, commit
//
// Business errors roll back and are not stored, so a retry re-evaluates them.
func (s *Service) inTx(ctx context.Context, dev auth.Device, idem Idem, fn func(q *db.Queries) (int, any, error)) (Response, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Response{}, fmt.Errorf("begin: %w", err)
	}
	// Rollback after a successful Commit is a no-op, so this is always safe.
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)

	if idem.Key != "" {
		if err := q.AcquireIdempotencyLock(ctx, db.AcquireIdempotencyLockParams{
			DeviceID: dev.ID.String(), Key: idem.Key,
		}); err != nil {
			return Response{}, fmt.Errorf("idempotency lock: %w", err)
		}
		stored, err := q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{DeviceID: dev.ID, Key: idem.Key})
		switch {
		case err == nil:
			if !bytes.Equal(stored.RequestHash, idem.RequestHash) {
				return Response{}, ErrKeyReused
			}
			return Response{Status: int(stored.ResponseStatus), Body: stored.ResponseBody, Replayed: true}, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return Response{}, fmt.Errorf("idempotency lookup: %w", err)
		}
	}

	status, v, err := fn(q)
	if err != nil {
		return Response{}, err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return Response{}, fmt.Errorf("marshal response: %w", err)
	}

	if idem.Key != "" {
		if err := q.SaveIdempotencyKey(ctx, db.SaveIdempotencyKeyParams{
			DeviceID:       dev.ID,
			Key:            idem.Key,
			RequestHash:    idem.RequestHash,
			ResponseStatus: int32(status), //nolint:gosec // HTTP status codes fit in int32
			ResponseBody:   body,
		}); err != nil {
			return Response{}, fmt.Errorf("save idempotency key: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Response{}, fmt.Errorf("commit: %w", err)
	}
	return Response{Status: status, Body: body}, nil
}

func lockSession(ctx context.Context, q *db.Queries, id, deviceID uuid.UUID) (db.Session, error) {
	sess, err := q.LockSession(ctx, db.LockSessionParams{ID: id, DeviceID: deviceID})
	if errors.Is(err, pgx.ErrNoRows) {
		// Also returned for another device's session: don't reveal it exists.
		return db.Session{}, ErrSessionNotFound
	}
	if err != nil {
		return db.Session{}, fmt.Errorf("lock session: %w", err)
	}
	return sess, nil
}

func enqueue(ctx context.Context, q *db.Queries, topic string, sessionID, eventID uuid.UUID, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}
	attrs := map[string]string{"event_id": eventID.String(), "topic": topic}
	// This request will have finished by the time the relay publishes the
	// row, so the trace has to travel inside it: the traceparent becomes a
	// message attribute, and the consumer continues the trace from it.
	otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(attrs))
	ab, err := json.Marshal(attrs)
	if err != nil {
		return fmt.Errorf("marshal attributes: %w", err)
	}
	return q.InsertOutbox(ctx, db.InsertOutboxParams{
		Topic: topic,
		// Events of one session keep their order in Pub/Sub.
		OrderingKey: sessionID.String(),
		Payload:     b,
		Attributes:  ab,
	})
}

func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
