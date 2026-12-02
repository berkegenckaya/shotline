// Command simulator is a fake launch monitor for demos and load checks.
// It starts a session, prints a link to watch it live, sends realistic
// shots through the public API (with retries and idempotency keys, like a
// real device on flaky Wi-Fi), then closes the session.
//
//	simulator -key slk_... [-api http://localhost:8080] [-shots 30] [-interval 2s] [-clubs pw,7i,dr]
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
)

// profile is a typical amateur launch for one club; every shot varies
// around it, with an occasional mishit.
type profile struct {
	ballMph, clubMph, launchDeg, spinRpm float64
}

var profiles = map[string]profile{
	"dr": {148, 102, 12.5, 2700},
	"3w": {138, 96, 11.5, 3600},
	"5i": {124, 86, 13.5, 5200},
	"7i": {115, 82, 17, 6800},
	"9i": {104, 77, 21, 8200},
	"pw": {97, 74, 25, 9000},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "simulator:", err)
		os.Exit(1)
	}
}

func run() error {
	api := flag.String("api", "http://localhost:8080", "ingest-api base URL")
	key := flag.String("key", os.Getenv("SHOTLINE_API_KEY"), "device API key (or SHOTLINE_API_KEY)")
	shots := flag.Int("shots", 30, "number of shots")
	interval := flag.Duration("interval", 2*time.Second, "time between shots")
	clubs := flag.String("clubs", "pw,7i,dr", "clubs to hit, in blocks of 5 shots each")
	flag.Parse()
	if *key == "" {
		return errors.New("-key or SHOTLINE_API_KEY is required")
	}
	bag := strings.Split(*clubs, ",")
	for _, c := range bag {
		if _, ok := profiles[c]; !ok {
			return fmt.Errorf("no profile for club %q", c)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := &client{base: strings.TrimRight(*api, "/"), key: *key, http: &http.Client{Timeout: 5 * time.Second}}

	var session struct {
		ID string `json:"id"`
	}
	if err := c.post(ctx, "/v1/sessions", "", nil, &session); err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	var watch struct {
		WatchURL string `json:"watch_url"`
	}
	if err := c.post(ctx, "/v1/sessions/"+session.ID+"/watch-token", "", nil, &watch); err != nil {
		return fmt.Errorf("watch token: %w", err)
	}
	// The chat token rides in the URL fragment, which the browser keeps to
	// itself: it is never sent to a server or in a Referer header.
	var chat struct {
		Token string `json:"token"`
	}
	if err := c.post(ctx, "/v1/chat/token", "", nil, &chat); err != nil {
		return fmt.Errorf("chat token: %w", err)
	}
	fmt.Printf("session %s\nwatch live: %s%s#chat=%s\n\n", session.ID, c.base, watch.WatchURL, chat.Token)

	for i := range *shots {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(*interval):
			}
		}
		club := bag[(i/5)%len(bag)]
		shot := makeShot(i+1, club)
		key := fmt.Sprintf("%s-%d", session.ID, i+1) // same key on every retry of this shot
		if err := c.post(ctx, "/v1/sessions/"+session.ID+"/shots", key, shot, nil); err != nil {
			return fmt.Errorf("shot %d: %w", i+1, err)
		}
		fmt.Printf("shot %2d  %-2s  %5.1f mph  %4.1f°  %5.0f rpm\n",
			i+1, club, shot["ball_speed_mph"], shot["launch_angle_deg"], shot["spin_rpm"])
	}

	if err := c.post(ctx, "/v1/sessions/"+session.ID+"/close", "close-"+session.ID, nil, nil); err != nil {
		return fmt.Errorf("close session: %w", err)
	}
	fmt.Println("\nsession closed")
	return nil
}

func makeShot(seq int, club string) map[string]any {
	p := profiles[club]
	// Demo noise, not secrets: math/rand is the right tool here.
	n := func(mean, sd float64) float64 { return mean + rand.NormFloat64()*sd } //nolint:gosec // see above
	clubMph := n(p.clubMph, p.clubMph*0.025)
	ball, launch, spin := n(p.ballMph, p.ballMph*0.025), n(p.launchDeg, 1.5), n(p.spinRpm, p.spinRpm*0.08)
	if rand.Float64() < 0.08 { //nolint:gosec // demo noise; thin or topped: less speed, lower launch
		ball *= 0.82
		launch -= 4
	}
	return map[string]any{
		"seq":                  seq,
		"club":                 club,
		"ball_speed_mph":       round1(ball),
		"club_speed_mph":       round1(clubMph),
		"launch_angle_deg":     round1(launch),
		"launch_direction_deg": round1(n(0.5, 2.5)),
		"spin_rpm":             math.Round(spin),
		"spin_axis_deg":        round1(n(2, 7)), // a slight fade on average
		"captured_at":          time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

type client struct {
	base, key string
	http      *http.Client
}

// post sends body as JSON and decodes the reply into out (if not nil).
// Network errors and 5xx are retried with the same idempotency key, so a
// retried shot is stored once.
func (c *client) post(ctx context.Context, path, idemKey string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	var lastErr error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode >= 500:
			lastErr = fmt.Errorf("%s: %s", resp.Status, raw)
			continue
		case resp.StatusCode >= 300:
			return fmt.Errorf("%s: %s", resp.Status, raw)
		}
		if out != nil {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
	return lastErr
}
