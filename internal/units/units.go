package units

// MphToMps converts miles per hour to meters per second.
func MphToMps(mph float64) float64 {
	return mph * 0.44704

}

// MetresToYards converts metres to yards (one yard is exactly 0.9144 m).
func MetresToYards(m float64) float64 {
	return m / 0.9144
}

// MpsToMph converts meters per second to miles per hour.
func MpsToMph(mps float64) float64 {
	return mps / 0.44704
}
