package units

import (
	"math"
	"testing"
)

func TestMphToMps(t *testing.T) {
	tests := []struct {
		name string
		mph  float64
		want float64
	}{
		{"zero", 0, 0},
		{name: "100 mph", mph: 100, want: 44.704},
		{name: "typical driver ball speed", mph: 150, want: 67.056},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MphToMps(tt.mph)
			if math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("MphToMps(%v) = %v, want %v", tt.mph, got, tt.want)
			}
		})
	}

}

func TestMetresToYards(t *testing.T) {
	if got := MetresToYards(0.9144); math.Abs(got-1) > 1e-12 {
		t.Errorf("MetresToYards(0.9144) = %v, want 1", got)
	}
	if got := MetresToYards(137.16); math.Abs(got-150) > 1e-9 {
		t.Errorf("MetresToYards(137.16) = %v, want 150", got)
	}
}

func TestMpsToMphRoundTrip(t *testing.T) {
	for _, mph := range []float64{0, 1, 99.5, 180} {
		if got := MpsToMph(MphToMps(mph)); math.Abs(got-mph) > 1e-9 {
			t.Errorf("MpsToMph(MphToMps(%v)) = %v", mph, got)
		}
	}
}
