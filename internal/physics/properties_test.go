package physics

import (
	"errors"
	"math"
	"testing"
)

// Property tests: instead of pinning exact numbers, they check rules any
// correct flight model must obey. They catch sign errors (like lift pointing
// down) that a single reference shot might hide.
func TestFlightProperties(t *testing.T) {
	base := Launch{BallSpeedMps: 60, LaunchAngleDeg: 14, SpinRpm: 5000}

	simulate := func(t *testing.T, l Launch) Result {
		t.Helper()
		r, err := Simulate(l)
		if err != nil {
			t.Fatalf("Simulate(%+v): %v", l, err)
		}
		return r
	}

	t.Run("a faster ball carries farther", func(t *testing.T) {
		prev := 0.0
		for _, speed := range []float64{30, 45, 60, 75} {
			l := base
			l.BallSpeedMps = speed
			carry := simulate(t, l).CarryM
			if carry <= prev {
				t.Fatalf("speed %.0f m/s carried %.1f m, not more than %.1f m", speed, carry, prev)
			}
			prev = carry
		}
	})

	t.Run("backspin keeps the ball in the air longer", func(t *testing.T) {
		noSpin := base
		noSpin.SpinRpm = 0
		if simulate(t, base).FlightTimeS <= simulate(t, noSpin).FlightTimeS {
			t.Fatal("spinning ball did not stay up longer than a knuckleball")
		}
	})

	t.Run("no tilt and no start direction flies straight", func(t *testing.T) {
		if lat := simulate(t, base).LateralM; math.Abs(lat) > 0.01 {
			t.Fatalf("lateral = %.3f m, want 0", lat)
		}
	})

	t.Run("spin axis curves the ball and mirrors exactly", func(t *testing.T) {
		right, left := base, base
		right.SpinAxisDeg, left.SpinAxisDeg = 15, -15
		r, l := simulate(t, right), simulate(t, left)
		if r.LateralM <= 0 || l.LateralM >= 0 {
			t.Fatalf("lateral right=%.1f left=%.1f; want right > 0 > left", r.LateralM, l.LateralM)
		}
		if math.Abs(r.LateralM+l.LateralM) > 1e-6 || math.Abs(r.CarryM-l.CarryM) > 1e-6 {
			t.Fatalf("not symmetric: right %+v, left %+v", r, l)
		}
	})

	t.Run("total distance is never shorter than carry", func(t *testing.T) {
		for _, spin := range []float64{0, 2000, 6000, 12000} {
			l := base
			l.SpinRpm = spin
			r := simulate(t, l)
			if r.TotalM < r.CarryM {
				t.Fatalf("spin %.0f: total %.1f < carry %.1f", spin, r.TotalM, r.CarryM)
			}
		}
	})

	t.Run("impossible launches are rejected", func(t *testing.T) {
		for _, l := range []Launch{
			{BallSpeedMps: 0, LaunchAngleDeg: 12, SpinRpm: 3000},
			{BallSpeedMps: -10, LaunchAngleDeg: 12, SpinRpm: 3000},
			{BallSpeedMps: 60, LaunchAngleDeg: 12, SpinRpm: -1},
			{BallSpeedMps: math.NaN(), LaunchAngleDeg: 12, SpinRpm: 3000},
		} {
			if _, err := Simulate(l); !errors.Is(err, ErrInvalidLaunch) {
				t.Errorf("Simulate(%+v) err = %v, want ErrInvalidLaunch", l, err)
			}
		}
	})
}
