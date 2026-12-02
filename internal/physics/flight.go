// Package physics simulates golf ball flight from launch monitor data.
//
// The model integrates the ball's equations of motion with gravity,
// aerodynamic drag and Magnus lift (the force that makes backspin keep a ball
// in the air and side spin curve it), using fourth-order Runge-Kutta.
// It is a pure function of its inputs: no I/O, trivially testable.
//
// Coordinates: x points at the target, y up, z to the right of the target
// line. Units are SI throughout.
package physics

import (
	"errors"
	"math"
)

// ModelVersion is stored with every computed metric so results can be
// recomputed or compared when the model changes.
const ModelVersion = "flight-v1"

// Ball and air constants (USGA ball limits, sea-level standard air).
const (
	ballMass     = 0.04593 // kg
	ballDiameter = 0.04267 // m
	ballRadius   = ballDiameter / 2
	ballArea     = math.Pi * ballRadius * ballRadius
	airDensity   = 1.225 // kg/m^3
	gravity      = 9.81  // m/s^2

	// Spin decays roughly exponentially in flight.
	spinDecaySeconds = 25.0

	dt       = 0.001 // integration step, s
	maxSteps = 30_000
)

// Launch is what a launch monitor measures at impact.
type Launch struct {
	BallSpeedMps       float64
	LaunchAngleDeg     float64 // vertical; positive is up
	LaunchDirectionDeg float64 // horizontal; positive is right of target
	SpinRpm            float64 // total spin
	SpinAxisDeg        float64 // tilt; positive tilts right and curves the ball right
}

// Result describes the simulated flight.
type Result struct {
	CarryM      float64 // distance along the target line where the ball lands
	TotalM      float64 // carry plus estimated roll
	ApexM       float64 // maximum height
	LateralM    float64 // landing offset from target line; positive is right
	FlightTimeS float64
	LandingDeg  float64 // descent angle at landing
}

// ErrInvalidLaunch is returned for launches the model cannot simulate.
var ErrInvalidLaunch = errors.New("physics: invalid launch")

type vec struct{ x, y, z float64 }

func (a vec) add(b vec) vec            { return vec{a.x + b.x, a.y + b.y, a.z + b.z} }
func (a vec) scale(k float64) vec      { return vec{a.x * k, a.y * k, a.z * k} }
func (a vec) norm() float64            { return math.Sqrt(a.x*a.x + a.y*a.y + a.z*a.z) }
func (a vec) cross(b vec) vec          { return vec{a.y*b.z - a.z*b.y, a.z*b.x - a.x*b.z, a.x*b.y - a.y*b.x} }
func (a vec) unit() vec                { return a.scale(1 / a.norm()) }
func deg(d float64) float64            { return d * math.Pi / 180 }
func rpmToRadPerSec(r float64) float64 { return r * 2 * math.Pi / 60 }

// Simulate flies the ball until it returns to launch height.
func Simulate(l Launch) (Result, error) {
	if l.BallSpeedMps <= 0 || l.SpinRpm < 0 || math.IsNaN(l.BallSpeedMps) {
		return Result{}, ErrInvalidLaunch
	}

	pitch, yaw := deg(l.LaunchAngleDeg), deg(l.LaunchDirectionDeg)
	vel := vec{
		x: math.Cos(pitch) * math.Cos(yaw),
		y: math.Sin(pitch),
		z: math.Cos(pitch) * math.Sin(yaw),
	}.scale(l.BallSpeedMps)

	// Pure backspin spins about the horizontal axis perpendicular to the
	// flight path; spin axis tilt rotates that axis about the flight path.
	// z x v gives lift up for a ball flying toward +x; tilting the axis
	// right (positive) turns part of that lift toward +z.
	tilt := deg(l.SpinAxisDeg)
	spinAxis := vec{x: 0, y: -math.Sin(tilt), z: math.Cos(tilt)}
	omega0 := rpmToRadPerSec(l.SpinRpm)

	var pos vec
	var t, apex float64

	accel := func(v vec, t float64) vec {
		speed := v.norm()
		a := vec{y: -gravity}
		if speed == 0 {
			return a
		}
		omega := omega0 * math.Exp(-t/spinDecaySeconds)
		s := ballRadius * omega / speed // spin factor
		cd, cl := dragCoefficient(s), liftCoefficient(s)
		q := 0.5 * airDensity * ballArea * speed * speed / ballMass

		a = a.add(v.unit().scale(-cd * q))
		if omega > 0 {
			liftDir := spinAxis.cross(v)
			if n := liftDir.norm(); n > 0 {
				a = a.add(liftDir.scale(cl * q / n))
			}
		}
		return a
	}

	for range maxSteps {
		// Classic RK4 on (position, velocity).
		k1v, k1p := accel(vel, t), vel
		k2v, k2p := accel(vel.add(k1v.scale(dt/2)), t+dt/2), vel.add(k1v.scale(dt/2))
		k3v, k3p := accel(vel.add(k2v.scale(dt/2)), t+dt/2), vel.add(k2v.scale(dt/2))
		k4v, k4p := accel(vel.add(k3v.scale(dt)), t+dt), vel.add(k3v.scale(dt))

		next := pos.add(k1p.add(k2p.scale(2)).add(k3p.scale(2)).add(k4p).scale(dt / 6))
		nextVel := vel.add(k1v.add(k2v.scale(2)).add(k3v.scale(2)).add(k4v).scale(dt / 6))

		if next.y < 0 && nextVel.y < 0 {
			// Interpolate the exact crossing of y = 0 inside this step.
			f := pos.y / (pos.y - next.y)
			land := pos.add(next.add(pos.scale(-1)).scale(f))
			t += dt * f
			horiz := math.Hypot(nextVel.x, nextVel.z)
			descent := math.Atan2(-nextVel.y, horiz) * 180 / math.Pi
			return Result{
				CarryM:      land.x,
				TotalM:      land.x + estimateRoll(horiz, descent, omega0*math.Exp(-t/spinDecaySeconds)),
				ApexM:       apex,
				LateralM:    land.z,
				FlightTimeS: t,
				LandingDeg:  descent,
			}, nil
		}

		pos, vel, t = next, nextVel, t+dt
		apex = math.Max(apex, pos.y)
	}
	return Result{}, ErrInvalidLaunch
}

// dragCoefficient and liftCoefficient are empirical fits for a dimpled
// golf ball as a function of spin factor S = r*omega/v, in the range of
// speeds a golf shot covers. They are deliberately simple and calibrated
// against tour-average reference shots in flight_test.go.
func dragCoefficient(s float64) float64 {
	return 0.21 + 0.25*s
}

func liftCoefficient(s float64) float64 {
	if s <= 0 {
		return 0
	}
	return math.Min(0.32, 0.43*math.Pow(s, 0.4))
}

// estimateRoll is a heuristic, not a simulation: the ball keeps a share of
// its horizontal speed after the first bounce, less when it lands steeply or
// with lots of spin, then decelerates under rolling friction.
func estimateRoll(horizSpeed, descentDeg, omega float64) float64 {
	const friction = 0.30 // effective fairway rolling resistance
	shallowness := math.Cos(deg(descentDeg))
	spinBrake := math.Max(0, 1-omega/rpmToRadPerSec(8000))
	v := 0.7 * horizSpeed * shallowness * spinBrake
	return v * v / (2 * friction * gravity)
}
