// Package vqueue is a small client for Vercel Queues, the broker the free
// hosted demo uses instead of Pub/Sub. It speaks the documented HTTP API
// (there is no Go SDK) and implements the same contract as the Pub/Sub
// adapter: outbox.Publisher for the relay and messaging.Handler consumers
// with retries and a dead-letter topic.
//
// Differences from Pub/Sub, and how this package bridges them:
//   - No message attributes: each message is a JSON envelope carrying the
//     attributes (event_id, topic, traceparent) next to the payload.
//   - No ordering keys: the key is ignored. The consumers already tolerate
//     out-of-order delivery (a session closed before its shots are done is
//     retried with ErrNotReady), so nothing depends on it.
//   - Names allow no dots: QueueName maps "shots.recorded" to "shots_recorded".
//   - No dead-letter policy: Consume moves a message to the dead-letter
//     topic itself after MaxDeliveryAttempts.
package vqueue

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// TokenFunc returns the bearer token for the next request. It is called
// on every request because the token is short-lived and refreshed on disk.
type TokenFunc func() (string, error)

// Client talks to one region of Vercel Queues. Messages can only be
// received from the region they were sent to, so producer and consumers
// must use the same region.
type Client struct {
	BaseURL string // e.g. https://fra1.vercel-queue.com/api/v3
	Token   TokenFunc
	HTTP    *http.Client
}

// New returns a client for region (a Vercel region id such as "fra1")
// that authenticates with the deployment's OIDC token.
func New(region string) *Client {
	return &Client{
		BaseURL: "https://" + region + ".vercel-queue.com/api/v3",
		Token:   TokenFromEnv,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// TokenFromEnv reads the Vercel OIDC token. A daemon gets it as a file
// (VERCEL_OIDC_TOKEN_FILE) that Vercel refreshes, so it is read each time;
// `vercel env pull` puts it in VERCEL_OIDC_TOKEN for local runs.
func TokenFromEnv() (string, error) {
	if path := os.Getenv("VERCEL_OIDC_TOKEN_FILE"); path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // the path comes from the platform, not from a request
		if err != nil {
			return "", fmt.Errorf("read OIDC token: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	if t := os.Getenv("VERCEL_OIDC_TOKEN"); t != "" {
		return t, nil
	}
	return "", errors.New("no Vercel OIDC token: set VERCEL_OIDC_TOKEN_FILE or VERCEL_OIDC_TOKEN")
}

// envelope is the body of every message: the payload plus the attributes
// Pub/Sub would carry next to it. Data is []byte, so encoding/json stores
// it as base64 and any payload survives the round trip.
type envelope struct {
	Attributes map[string]string `json:"attributes,omitempty"`
	Data       []byte            `json:"data"`
}

// Message is one received message, leased until it is acked or retried.
type Message struct {
	ID            string
	ReceiptHandle string
	DeliveryCount int // 1 on the first delivery
	Data          []byte
	Attributes    map[string]string
}

// StatusError is a response the API did not answer with success.
type StatusError struct {
	Op     string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("vercel queues %s: status %d: %s", e.Op, e.Status, e.Body)
}

// Publish sends one message to topic. It satisfies outbox.Publisher. The
// event_id attribute becomes the idempotency key, so when the relay sends
// a row again (it died before marking it published) the queue drops the
// copy. orderingKey is ignored: see the package comment.
func (c *Client) Publish(ctx context.Context, topic, orderingKey string, data []byte, attrs map[string]string) error {
	_ = orderingKey
	return c.publish(ctx, topic, data, attrs, attrs["event_id"])
}

// publish sends one message; an empty idempotencyKey sends none.
func (c *Client) publish(ctx context.Context, topic string, data []byte, attrs map[string]string, idempotencyKey string) error {
	body, err := json.Marshal(envelope{Attributes: attrs, Data: data})
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, topicPath(topic), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Vqs-Idempotency-Key", idempotencyKey)
	}
	// 201: stored. 202: accepted during a regional failover and stored later.
	return c.do(req, "publish", nil, http.StatusCreated, http.StatusAccepted)
}

// receivedLine is one line of an NDJSON receive response.
type receivedLine struct {
	MessageID     string `json:"messageId"`
	ReceiptHandle string `json:"receiptHandle"`
	DeliveryCount int    `json:"deliveryCount"`
	Body          []byte `json:"body"` // base64 in JSON
}

// Receive leases up to max (1-10) messages of topic for consumer group for
// the visibility period; it returns none when the topic is empty. Each
// consumer group gets every message of the topic.
func (c *Client) Receive(ctx context.Context, topic, group string, max int, visibility time.Duration) ([]Message, error) {
	req, err := c.newRequest(ctx, http.MethodPost, consumerPath(topic, group), nil)
	if err != nil {
		return nil, err
	}
	// NDJSON (one JSON object per line) is easier to read than multipart;
	// the base64 overhead does not matter for messages of a few hundred bytes.
	req.Header.Set("Accept", "application/x-ndjson")
	req.Header.Set("Vqs-Max-Messages", strconv.Itoa(max))
	req.Header.Set("Vqs-Visibility-Timeout-Seconds", strconv.Itoa(int(visibility.Seconds())))

	var msgs []Message
	err = c.do(req, "receive", func(body io.Reader) error {
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
		for sc.Scan() {
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			var line receivedLine
			if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
				return fmt.Errorf("decode received message: %w", err)
			}
			m := Message{ID: line.MessageID, ReceiptHandle: line.ReceiptHandle, DeliveryCount: line.DeliveryCount}
			var env envelope
			if err := json.Unmarshal(line.Body, &env); err != nil {
				// Not one of ours: hand the raw body over and let the
				// handler reject it, so it ends in the dead-letter topic.
				m.Data = line.Body
			} else {
				m.Data, m.Attributes = env.Data, env.Attributes
			}
			msgs = append(msgs, m)
		}
		return sc.Err()
	}, http.StatusOK, http.StatusNoContent)
	return msgs, err
}

// Ack deletes a processed message for this consumer group.
func (c *Client) Ack(ctx context.Context, topic, group, receiptHandle string) error {
	req, err := c.newRequest(ctx, http.MethodDelete, leasePath(topic, group, receiptHandle), nil)
	if err != nil {
		return err
	}
	return c.do(req, "ack", nil, http.StatusNoContent)
}

// Retry gives a message back to the queue to be delivered again after
// delay. It is the nack: the delay is the retry backoff.
func (c *Client) Retry(ctx context.Context, topic, group, receiptHandle string, delay time.Duration) error {
	body, _ := json.Marshal(map[string]int{"visibilityTimeoutSeconds": int(delay.Seconds())})
	req, err := c.newRequest(ctx, http.MethodPatch, leasePath(topic, group, receiptHandle), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, "retry", nil, http.StatusOK)
}

// QueueName maps a shotline topic or consumer name to one Vercel Queues
// accepts (letters, digits, _ and -): "shots.recorded" -> "shots_recorded".
func QueueName(name string) string {
	return strings.ReplaceAll(name, ".", "_")
}

func topicPath(topic string) string {
	return "/topic/" + url.PathEscape(QueueName(topic))
}

func consumerPath(topic, group string) string {
	return topicPath(topic) + "/consumer/" + url.PathEscape(QueueName(group))
}

func leasePath(topic, group, receiptHandle string) string {
	return consumerPath(topic, group) + "/lease/" + url.PathEscape(receiptHandle)
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	token, err := c.Token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

// do sends req and accepts the listed statuses. read, when set, gets the
// body of a 200 response.
func (c *Client) do(req *http.Request, op string, read func(io.Reader) error, ok ...int) error {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("vercel queues %s: %w", op, err)
	}
	defer func() { _ = resp.Body.Close() }()

	for _, s := range ok {
		if resp.StatusCode == s {
			if read != nil && resp.StatusCode == http.StatusOK {
				return read(resp.Body)
			}
			_, _ = io.Copy(io.Discard, resp.Body) // lets the connection be reused
			return nil
		}
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return &StatusError{Op: op, Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
}
