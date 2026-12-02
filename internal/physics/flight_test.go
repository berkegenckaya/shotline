package physics

import (
	"math"
	"testing"
)

const mph = 0.44704 // m/s per mph; units.MphToMps would create an import just for a constant
const yard = 0.9144 // m

// Reference shots: published PGA Tour average launch conditions and the
// carry distances measured for them. The model is calibrated against these;
// a change that drifts more than 5% from any of them is a regression.
func TestSimulateMatchesTourAverages(t *testing.T) {
	tests := []struct {
		name      string
		launch    Launch
		carryYd   float64
		landDeg   float64
		tolerance float64 // fraction
	}{
		{"driver", Launch{BallSpeedMps: 167 * mph, LaunchAngleDeg: 10.9, SpinRpm: 2686}, 275, 38, 0.05},
		{"7 iron", Launch{BallSpeedMps: 120 * mph, LaunchAngleDeg: 16.3, SpinRpm: 7097}, 172, 50, 0.05},
		{"pitching wedge", Launch{BallSpeedMps: 102 * mph, LaunchAngleDeg: 24.2, SpinRpm: 9304}, 136, 52, 0.05},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Simulate(tt.launch)
			if err != nil {
				t.Fatal(err)
			}
			want := tt.carryYd * yard
			if diff := math.Abs(got.CarryM-want) / want; diff > tt.tolerance {
				t.Errorf("carry = %.1f m, want %.1f m ±%.0f%% (off by %.1f%%)",
					got.CarryM, want, tt.tolerance*100, diff*100)
			}
			// Landing angle is checked loosely: it drives the roll estimate.
			if math.Abs(got.LandingDeg-tt.landDeg) > 8 {
				t.Errorf("landing angle = %.1f°, want about %.0f°", got.LandingDeg, tt.landDeg)
			}
			if got.TotalM < got.CarryM {
				t.Errorf("total %.1f < carry %.1f", got.TotalM, got.CarryM)
			}
		})
	}
}
