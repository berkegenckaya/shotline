// Package ingest accepts sessions and shots from launch monitors and records
// them together with the events other services consume.
package ingest

import (
	"fmt"
	"time"
)

// Clubs a launch monitor may report.
var validClubs = map[string]bool{
	"dr": true, "3w": true, "5w": true, "hy": true,
	"3i": true, "4i": true, "5i": true, "6i": true, "7i": true, "8i": true, "9i": true,
	"pw": true, "gw": true, "sw": true, "lw": true,
}

// ShotRequest is the body of POST /v1/sessions/{id}/shots.
// Speeds arrive in mph (what golf devices report) and are stored in m/s.
type ShotRequest struct {
	Seq                int32     `json:"seq"`
	Club               string    `json:"club"`
	BallSpeedMph       float64   `json:"ball_speed_mph"`
	ClubSpeedMph       *float64  `json:"club_speed_mph,omitempty"` // not every device measures it
	LaunchAngleDeg     float64   `json:"launch_angle_deg"`
	LaunchDirectionDeg float64   `json:"launch_direction_deg"`
	SpinRpm            float64   `json:"spin_rpm"`
	SpinAxisDeg        float64   `json:"spin_axis_deg"`
	CapturedAt         time.Time `json:"captured_at"`
}

// Validate returns field -> problem for every invalid field, or nil.
// Ranges are deliberately generous: they reject sensor glitches and client
// bugs, not unusual but real shots.
func (s ShotRequest) Validate(now time.Time) map[string]string {
	errs := map[string]string{}

	if s.Seq < 1 {
		errs["seq"] = "must be >= 1"
	}
	if !validClubs[s.Club] {
		errs["club"] = fmt.Sprintf("unknown club %q", s.Club)
	}
	between(errs, "ball_speed_mph", s.BallSpeedMph, 5, 250)
	if s.ClubSpeedMph != nil {
		between(errs, "club_speed_mph", *s.ClubSpeedMph, 5, 160)
	}
	between(errs, "launch_angle_deg", s.LaunchAngleDeg, -20, 80)
	between(errs, "launch_direction_deg", s.LaunchDirectionDeg, -45, 45)
	between(errs, "spin_rpm", s.SpinRpm, 0, 15000)
	between(errs, "spin_axis_deg", s.SpinAxisDeg, -90, 90)

	switch {
	case s.CapturedAt.IsZero():
		errs["captured_at"] = "is required"
	case s.CapturedAt.After(now.Add(5 * time.Minute)):
		errs["captured_at"] = "is in the future"
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

func between(errs map[string]string, field string, v, lo, hi float64) {
	if v < lo || v > hi {
		errs[field] = fmt.Sprintf("must be between %g and %g", lo, hi)
	}
}
