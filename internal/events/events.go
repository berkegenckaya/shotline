// Package events defines the messages services exchange over Pub/Sub.
//
// These structs are the contract between ingest-api and processor. Fields are
// only ever added (never renamed or removed) so old and new versions of each
// service can run side by side during a deploy.
package events

import (
	"time"

	"github.com/google/uuid"
)

// Pub/Sub topic names.
const (
	TopicShotRecorded  = "shots.recorded"
	TopicSessionClosed = "sessions.closed"
)

// ShotProcessedChannel is the Postgres NOTIFY channel the processor
// signals on after storing a shot's metrics; live views LISTEN on it.
// Payload: {"session_id": ..., "shot_id": ...}.
const ShotProcessedChannel = "shot_processed"

// SessionSummaryChannel is signalled after a closed session's coaching
// summary is stored (or skipped). Payload: {"session_id": ...}.
const SessionSummaryChannel = "session_summary"

// ShotRecorded is published once for every stored shot.
type ShotRecorded struct {
	EventID    uuid.UUID `json:"event_id"`
	OccurredAt time.Time `json:"occurred_at"`

	ShotID             uuid.UUID `json:"shot_id"`
	SessionID          uuid.UUID `json:"session_id"`
	AthleteID          uuid.UUID `json:"athlete_id"`
	Seq                int32     `json:"seq"`
	Club               string    `json:"club"`
	BallSpeedMps       float64   `json:"ball_speed_mps"`
	ClubSpeedMps       *float64  `json:"club_speed_mps,omitempty"`
	LaunchAngleDeg     float64   `json:"launch_angle_deg"`
	LaunchDirectionDeg float64   `json:"launch_direction_deg"`
	SpinRpm            float64   `json:"spin_rpm"`
	SpinAxisDeg        float64   `json:"spin_axis_deg"`
	CapturedAt         time.Time `json:"captured_at"`
}

// SessionClosed is published when a device ends a session.
type SessionClosed struct {
	EventID    uuid.UUID `json:"event_id"`
	OccurredAt time.Time `json:"occurred_at"`

	SessionID uuid.UUID `json:"session_id"`
	AthleteID uuid.UUID `json:"athlete_id"`
	ShotCount int64     `json:"shot_count"`
}
