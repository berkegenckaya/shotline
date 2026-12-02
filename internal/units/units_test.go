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
