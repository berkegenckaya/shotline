package vqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/berkegenckaya/shotline/internal/messaging"
	"github.com/berkegenckaya/shotline/internal/platform/vqueue"
)

// fakeQueue is an in-memory stand-in for the Vercel Queues HTTP API, with
// just enough behavior for the client: publish with idempotency keys,
// lease, ack and retry. One consumer group per topic; retry delays are
// recorded but not waited for, so tests stay fast.
type fakeQueue struct {
	mu      sync.Mutex
	topics  map[string][]*fakeMsg
	keys    map[string]bool
	seq     int
	tokens  []string
	retries []int // visibilityTimeoutSeconds of each retry call
}

type fakeMsg struct {
	id         string
	body       []byte
	deliveries int
	leased     bool
	acked      bool
}

func newFake(t *testing.T) (*fakeQueue, *vqueue.Client) {
	t.Helper()
	f := &fakeQueue{topics: map[string][]*fakeMsg{}, keys: map[string]bool{}}
	mux := http.NewServeMux()
	// Real queue names allow no dots; the fake rejects them the same way.
	mux.HandleFunc("POST /api/v3/topic/{topic}", f.publish)
	mux.HandleFunc("POST /api/v3/topic/{topic}/consumer/{group}", f.receive)
	mux.HandleFunc("DELETE /api/v3/topic/{topic}/consumer/{group}/lease/{rh}", f.ack)
	mux.HandleFunc("PATCH /api/v3/topic/{topic}/consumer/{group}/lease/{rh}", f.retry)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := &vqueue.Client{
		BaseURL: srv.URL + "/api/v3",
		Token:   func() (string, error) { return "test-token", nil },
		HTTP:    srv.Client(),
	}
	return f, c
}

func (f *fakeQueue) publish(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.PathValue("topic"), ".") {
		http.Error(w, "invalid topic name", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, r.Header.Get("Authorization"))
	topic := r.PathValue("topic")
	if key := r.Header.Get("Vqs-Idempotency-Key"); key != "" {
		if f.keys[topic+"/"+key] {
			w.WriteHeader(http.StatusCreated) // duplicates are dropped silently
			return
		}
		f.keys[topic+"/"+key] = true
	}
	f.seq++
	id := fmt.Sprintf("msg_%d", f.seq)
	f.topics[topic] = append(f.topics[topic], &fakeMsg{id: id, body: body})
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"messageId": id})
}

func (f *fakeQueue) receive(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != "application/x-ndjson" {
		http.Error(w, "bad accept", http.StatusBadRequest)
		return
	}
	limit, _ := strconv.Atoi(r.Header.Get("Vqs-Max-Messages"))
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines [][]byte
	for _, m := range f.topics[r.PathValue("topic")] {
		if len(lines) == limit {
			break
		}
		if m.leased || m.acked {
			continue
		}
		m.leased = true
		m.deliveries++
		line, _ := json.Marshal(map[string]any{
			"messageId":     m.id,
			"receiptHandle": fmt.Sprintf("%s/%d", m.id, m.deliveries),
			"deliveryCount": m.deliveries,
			"body":          m.body, // []byte: base64, as the real API sends it
		})
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	for _, l := range lines {
		_, _ = w.Write(append(l, '\n'))
	}
}

// byReceipt finds the leased message a receipt handle belongs to.
func (f *fakeQueue) byReceipt(topic, rh string) *fakeMsg {
	for _, m := range f.topics[topic] {
		if m.leased && fmt.Sprintf("%s/%d", m.id, m.deliveries) == rh {
			return m
		}
	}
	return nil
}

func (f *fakeQueue) ack(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.byReceipt(r.PathValue("topic"), r.PathValue("rh"))
	if m == nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	m.leased, m.acked = false, true
	w.WriteHeader(http.StatusNoContent)
}

func (f *fakeQueue) retry(w http.ResponseWriter, r *http.Request) {
	var body struct {
		VisibilityTimeoutSeconds int `json:"visibilityTimeoutSeconds"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.byReceipt(r.PathValue("topic"), r.PathValue("rh"))
	if m == nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	m.leased = false
	f.retries = append(f.retries, body.VisibilityTimeoutSeconds)
	_, _ = w.Write([]byte(`{"success":true}`))
}

// state returns how many messages topic holds and how many are acked.
func (f *fakeQueue) state(topic string) (total, acked int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.topics[vqueue.QueueName(topic)] {
		total++
		if m.acked {
			acked++
		}
	}
	return total, acked
}

// consume runs Consume until the test ends.
func consume(t *testing.T, c *vqueue.Client, topic string, h messaging.Handler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- vqueue.Consume(ctx, c, topic, "test-group",
			vqueue.ConsumeOptions{MaxOutstanding: 4, IdleWait: 5 * time.Millisecond}, h, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Consume: %v", err)
		}
	})
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPublishDeduplicatesByEventID(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	attrs := map[string]string{"event_id": "evt-1"}

	// The relay sends a row twice when it dies before marking it published.
	for range 2 {
		if err := c.Publish(ctx, "shots", "session-1", []byte(`{"n":1}`), attrs); err != nil {
			t.Fatal(err)
		}
	}
	if total, _ := f.state("shots"); total != 1 {
		t.Fatalf("topic holds %d messages, want 1", total)
	}
	if got := f.tokens[0]; got != "Bearer test-token" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestConsumeDeliversPayloadAndAttributes(t *testing.T) {
	f, c := newFake(t)
	if err := c.Publish(context.Background(), "shots.recorded", "", []byte(`{"n":1}`), map[string]string{"event_id": "evt-1"}); err != nil {
		t.Fatal(err)
	}

	got := make(chan string, 1)
	consume(t, c, "shots.recorded", func(_ context.Context, data []byte) error {
		got <- string(data)
		return nil
	})

	if d := <-got; d != `{"n":1}` {
		t.Fatalf("handler got %s", d)
	}
	eventually(t, func() bool { _, acked := f.state("shots.recorded"); return acked == 1 })
}

func TestConsumeRetriesWithBackoff(t *testing.T) {
	f, c := newFake(t)
	if err := c.Publish(context.Background(), "shots", "", []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	calls := 0
	consume(t, c, "shots", func(context.Context, []byte) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls < 3 {
			return errors.New("database blip")
		}
		return nil
	})

	eventually(t, func() bool { _, acked := f.state("shots"); return acked == 1 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []int{1, 2}; fmt.Sprint(f.retries) != fmt.Sprint(want) {
		t.Fatalf("retry delays = %v, want %v", f.retries, want)
	}
}

func TestConsumeDeadLettersPermanentFailureAtOnce(t *testing.T) {
	f, c := newFake(t)
	if err := c.Publish(context.Background(), "sessions", "", []byte(`not json`), map[string]string{"event_id": "evt-9"}); err != nil {
		t.Fatal(err)
	}

	consume(t, c, "sessions", func(context.Context, []byte) error {
		return fmt.Errorf("%w: decode: bad payload", messaging.ErrPermanent)
	})

	eventually(t, func() bool { _, acked := f.state("sessions"); return acked == 1 })
	if total, _ := f.state(messaging.DeadLetterTopic); total != 1 {
		t.Fatalf("dead-letter topic holds %d messages, want 1", total)
	}

	// The dead-lettered copy keeps the payload and says why it failed.
	msgs, err := c.Receive(context.Background(), messaging.DeadLetterTopic, "inspect", 1, time.Minute)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("receive dead letter: %v, %d messages", err, len(msgs))
	}
	m := msgs[0]
	if string(m.Data) != "not json" || m.Attributes["event_id"] != "evt-9" ||
		m.Attributes[vqueue.AttrSourceConsumer] != "test-group" ||
		m.Attributes[messaging.AttrError] != "permanent failure: decode: bad payload" {
		t.Fatalf("dead letter = %q %v", m.Data, m.Attributes)
	}
	if f.retries != nil {
		t.Fatalf("permanent failure was retried: %v", f.retries)
	}
}

func TestConsumeDeadLettersAfterMaxAttempts(t *testing.T) {
	f, c := newFake(t)
	if err := c.Publish(context.Background(), "shots", "", []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}

	consume(t, c, "shots", func(context.Context, []byte) error {
		return errors.New("always fails")
	})

	eventually(t, func() bool { _, acked := f.state("shots"); return acked == 1 })
	if total, _ := f.state(messaging.DeadLetterTopic); total != 1 {
		t.Fatalf("dead-letter topic holds %d messages, want 1", total)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.retries) != messaging.MaxDeliveryAttempts-1 {
		t.Fatalf("retried %d times, want %d", len(f.retries), messaging.MaxDeliveryAttempts-1)
	}
}
