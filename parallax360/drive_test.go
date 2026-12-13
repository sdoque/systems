/*******************************************************************************
 * Copyright (c) 2026 Synecdoque
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, subject to the following conditions:
 *
 * The software is licensed under the MIT License. See the LICENSE file in this
 * repository for details.
 *
 * Contributors:
 *   Jan A. van Deventer, Luleå - initial implementation
 ***************************************************************************SDG*/

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/usecases"
)

//-------------------------------------A simulated ActivityBot

// robot stands in for the two servos and their sensors. Each turns at the speed
// its pulse asks for, as a servo would and not as the model in servo.go says:
// slower at the top, with a wider deadband, so the speed loop has something to
// correct.
type robot struct {
	pulse   [2]int
	ccw     [2]float64 // shaft revolutions, counterclockwise
	sensors [2]*sensor
	fb      []*wheelFeedback

	rpmAtFull [2]float64 // what each servo really reaches
	blocked   [2]bool    // held still, whatever the pulse
	reversed  [2]bool    // turns the other way from its pulse
	mute      [2]bool    // its feedback wire says nothing
}

func newRobot(fb []*wheelFeedback) *robot {
	r := &robot{fb: fb, rpmAtFull: [2]float64{118, 124}, pulse: [2]int{1500, 1500}}
	for i := range r.sensors {
		r.sensors[i] = newSensor()
	}
	return r
}

func (r *robot) setPulse(wheel int, us int) error { r.pulse[wheel] = us; return nil }
func (r *robot) close()                           {}

// shaftRPM is what a pulse really does: a deadband of ±25 µs, then linear to
// full at ±220.
func (r *robot) shaftRPM(i int) float64 {
	off := float64(r.pulse[i] - 1500)
	if math.Abs(off) <= 25 || r.blocked[i] {
		return 0
	}
	v := (math.Abs(off) - 25) / (220 - 25) * r.rpmAtFull[i]
	v = math.Min(v, r.rpmAtFull[i])
	if (off < 0) != r.reversed[i] {
		v = -v
	}
	return v
}

// advance runs the robot for one control period, its sensors speaking at 910
// Hz all the while.
func (r *robot) advance(at time.Time) {
	for i := range r.sensors {
		s := r.sensors[i]
		perCycle := r.shaftRPM(i) / 60 * float64(s.period) / 1e9
		for n := uint64(0); n*s.period < uint64(cycle); n++ {
			if !r.mute[i] {
				s.cycle(r.fb[i], r.ccw[i], at)
			} else {
				s.ns += s.period
			}
			r.ccw[i] += perCycle
		}
	}
}

func testDrivetrain(t *testing.T, certified bool) (*drivetrain, *robot) {
	t.Helper()
	sys := components.NewSystem("parallax360", context.Background())
	sys.Husk = &components.Husk{}
	if certified {
		close(usecases.EnsureCertReady(&sys))
	}
	d := newDrivetrain(defaultConfig(), &sys, nil)
	r := newRobot(d.fb)
	d.out = r
	return d, r
}

// drive runs n control periods from start with the pilot saying nothing, and
// returns when it got to.
func drive(d *drivetrain, r *robot, start time.Time, n int) time.Time {
	return run(d, r, start, n, false)
}

// piloted runs n control periods with the pilot in control speaking every
// period, as the gamer does.
func piloted(d *drivetrain, r *robot, start time.Time, n int) time.Time {
	return run(d, r, start, n, true)
}

func run(d *drivetrain, r *robot, start time.Time, n int, speaking bool) time.Time {
	now := start
	for i := 0; i < n; i++ {
		now = now.Add(cycle)
		if speaking {
			d.mu.Lock()
			d.helm.heard = now
			d.mu.Unlock()
		}
		r.advance(now)
		d.step(now, cycle.Seconds())
	}
	return now
}

// forward is how far a wheel has rolled forward, in meters, as the robot
// really moved and not as the sensor says.
func (r *robot) forward(d *drivetrain, i int) float64 {
	return d.forwardSign(i) * r.ccw[i] * d.cfg.WheelCircumference
}

//-------------------------------------The geometry and the pulse

func TestTheInnerWheelGoesSlowerAndAnOverfastTurnKeepsItsCurve(t *testing.T) {
	const track = 0.1
	l, r := wheelSpeeds(0.2, 5, track, 1)
	if math.Abs(l-0.15) > 1e-9 || math.Abs(r-0.25) > 1e-9 {
		t.Errorf("a left turn of radius 0.2 m at 0.2 m/s gives %.3f, %.3f; want 0.15 left, 0.25 right", l, r)
	}
	l, r = wheelSpeeds(0.2, 5, track, 0.125)
	if math.Abs(r-0.125) > 1e-9 || math.Abs(l/r-0.6) > 1e-9 {
		t.Errorf("slowed to the limit, the wheels are %.3f, %.3f: the outer at the limit and the ratio kept", l, r)
	}
	if l, r := wheelSpeeds(-0.2, 0, track, 1); l != -0.2 || r != -0.2 {
		t.Errorf("straight back is %.3f, %.3f", l, r)
	}
}

// The pulse is Parallax's table: 1520 to 1720 µs counterclockwise, 1480 to
// 1280 clockwise, the middle of the deadband for nothing.
func TestThePulseIsTheDatasheetsTable(t *testing.T) {
	m := defaultServo()
	for _, c := range []struct {
		rpm  float64
		want int
	}{{0, 1500}, {0.001, 1520}, {140, 1720}, {200, 1720}, {-140, 1280}, {70, 1620}, {-70, 1380}} {
		if got := m.pulse(c.rpm); got != c.want {
			t.Errorf("%.3f rev/min counterclockwise is %d µs, want %d", c.rpm, got, c.want)
		}
	}
}

//-------------------------------------Driving

// Told to go straight, the two wheels roll the same distance, though one servo
// is 5 % stronger than the other and neither is the datasheet's: the loop
// follows a position, not just a speed, and that is what keeps the heading.
func TestStraightIsStraightWithMismatchedServos(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.velocity, d.byVehicle = 0.2, true

	end := piloted(d, r, now, 250) // 5 s

	left, right := r.forward(d, 0), r.forward(d, 1)
	if d.helm.stopped {
		t.Fatalf("the robot stopped: %s", d.helm.why)
	}
	if math.Abs(left-right) > 0.0005 {
		t.Errorf("after 5 s the wheels rolled %.4f and %.4f m: a heading error of %.1f°",
			left, right, (right-left)/d.cfg.Track*180/math.Pi)
	}
	// 0.2 m/s for 5 s, less what the ramp took.
	if left < 0.9 || left > 1.0 {
		t.Errorf("the robot went %.3f m, want about 0.95", left)
	}
	// The left shaft turns counterclockwise to roll forward, the right
	// clockwise: they face away from each other.
	if r.ccw[0] <= 0 || r.ccw[1] >= 0 {
		t.Errorf("the shafts turned %.2f and %.2f revolutions counterclockwise", r.ccw[0], r.ccw[1])
	}
	// What the sensors say is what happened.
	got, _ := d.wheel(0, end)
	if math.Abs(got.revs*d.cfg.WheelCircumference-left) > 0.002 {
		t.Errorf("the left wheel reports %.4f m and rolled %.4f", got.revs*d.cfg.WheelCircumference, left)
	}
}

// A curve to the left: the right wheel, on the outside, rolls farther, in the
// ratio of the radii.
func TestACurveToTheLeft(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.velocity, d.curvature, d.byVehicle = 0.15, 4, true // a radius of 25 cm
	piloted(d, r, now, 250)
	left, right := r.forward(d, 0), r.forward(d, 1)
	want := (1 + 4*d.cfg.Track/2) / (1 - 4*d.cfg.Track/2)
	if math.Abs(right/left-want) > 0.02 {
		t.Errorf("the wheels rolled %.3f and %.3f m, a ratio of %.3f; want %.3f", left, right, right/left, want)
	}
}

//-------------------------------------Stopping

func TestAPilotThatGoesSilentStopsTheRobot(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.velocity, d.byVehicle = 0.2, true
	drive(d, r, now, 30) // 600 ms with nothing heard
	if !d.helm.stopped {
		t.Fatal("the robot kept going with nobody in control")
	}
	if r.pulse != [2]int{1500, 1500} {
		t.Errorf("stopped, the pulses are %v, want the middle of the deadband", r.pulse)
	}
}

func TestSilentFeedbackStopsTheRobot(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.velocity, d.byVehicle = 0.2, true
	now = piloted(d, r, now, 10)
	r.mute[1] = true
	piloted(d, r, now, 10)
	if !d.helm.stopped || !strings.Contains(d.helm.why, "Right wheel's feedback") {
		t.Errorf("the right wheel's sensor went quiet and the robot did not stop for it (stopped %v: %q)", d.helm.stopped, d.helm.why)
	}
}

func TestABlockedWheelStopsTheRobot(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.velocity, d.byVehicle = 0.2, true
	r.blocked[0] = true
	piloted(d, r, now, 80)
	if !d.helm.stopped || !strings.Contains(d.helm.why, "held back") {
		t.Errorf("a wheel held still did not stop the robot (stopped %v: %q)", d.helm.stopped, d.helm.why)
	}
}

// A wheel whose feedback disagrees with its command, as when the two yellow
// wires are swapped and one wheel's sensor is read for the other.
func TestAWheelTurningAgainstItsCommandStopsTheRobot(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	d.setpoint[1] = 60
	r.reversed[1] = true
	piloted(d, r, now, 80)
	if !d.helm.stopped || !strings.Contains(d.helm.why, "Right") {
		t.Errorf("a wheel turning the wrong way did not stop the robot (stopped %v: %q)", d.helm.stopped, d.helm.why)
	}
}

// At rest the pulse is the middle of the deadband: a servo held at a position
// against the deadband buzzes about it.
func TestAtRestTheServosAreLeftAlone(t *testing.T) {
	d, r := testDrivetrain(t, true)
	now := time.Now()
	d.helm.take(pad, now)
	drive(d, r, now, 10)
	if r.pulse != [2]int{1500, 1500} {
		t.Errorf("with nothing commanded the pulses are %v", r.pulse)
	}
}

//-------------------------------------Through the services

func as(r *http.Request, cn string) *http.Request {
	if cn != "" {
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: cn}}}}
	}
	return r
}

func put(t *testing.T, handler func(http.ResponseWriter, *http.Request), cn, value string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"value": `+value+`, "version": "SignalA_v1.0"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, as(r, cn))
	return w
}

// The gamer drives it as it drives the loader: take control, then velocity and
// curvature; a stop from anyone stops it; only the gamer takes it back.
func TestTheGamerDrivesItAsItDrivesTheLoader(t *testing.T) {
	d, r := testDrivetrain(t, true)
	vehicle := &Traits{name: "Vehicle", kind: "vehicle", wheel: -1, dt: d}
	left := &Traits{name: "Left", kind: "wheel", wheel: 0, dt: d}

	if w := put(t, vehicle.velocityService, "gamer", "0.2"); w.Code != http.StatusConflict {
		t.Fatalf("a velocity before anyone took control got %d", w.Code)
	}
	if w := put(t, vehicle.controlService, "gamer", "1"); w.Code != http.StatusOK {
		t.Fatalf("the gamer taking control got %d: %s", w.Code, w.Body)
	}
	if w := put(t, vehicle.velocityService, "gamer", "5"); w.Code != http.StatusOK {
		t.Fatalf("the gamer's velocity got %d: %s", w.Code, w.Body)
	}
	if lim := d.maxWheelSpeed(); d.velocity != lim {
		t.Errorf("5 m/s was taken as %.3f; the limit is %.3f", d.velocity, lim)
	}
	if w := put(t, vehicle.curvatureService, "chauffeur", "1"); w.Code != http.StatusConflict {
		t.Errorf("the chauffeur steering while the gamer had control got %d", w.Code)
	}
	drive(d, r, time.Now(), 5)
	if r.pulse[0] == 1500 {
		t.Fatal("the wheels did not start")
	}
	if w := put(t, vehicle.stopService, "painter", "1"); w.Code != http.StatusOK {
		t.Fatalf("a stop got %d", w.Code)
	}
	drive(d, r, time.Now(), 1)
	if r.pulse != [2]int{1500, 1500} {
		t.Errorf("after a stop the pulses are %v", r.pulse)
	}
	if w := put(t, left.setpointService, "gamer", "30"); w.Code != http.StatusConflict {
		t.Errorf("a setpoint after a stop got %d", w.Code)
	}
	if w := put(t, vehicle.controlService, "chauffeur", "1"); w.Code != http.StatusConflict {
		t.Errorf("the chauffeur taking control after a stop got %d", w.Code)
	}
	if w := put(t, vehicle.controlService, "gamer", "1"); w.Code != http.StatusOK {
		t.Errorf("the gamer taking control after a stop got %d", w.Code)
	}
}

// A wheel's setpoint takes it off the vehicle's command; the other wheel keeps
// what it was last given, so it does not lurch.
func TestAWheelSetpointLeavesTheVehicleCommand(t *testing.T) {
	d, r := testDrivetrain(t, true)
	vehicle := &Traits{name: "Vehicle", kind: "vehicle", wheel: -1, dt: d}
	right := &Traits{name: "Right", kind: "wheel", wheel: 1, dt: d}
	put(t, vehicle.controlService, "gamer", "1")
	put(t, vehicle.velocityService, "gamer", "0.2")
	now := piloted(d, r, time.Now(), 1)
	leftBefore := d.setpoint[0]
	if w := put(t, right.setpointService, "gamer", "-40"); w.Code != http.StatusOK {
		t.Fatalf("a wheel setpoint got %d", w.Code)
	}
	piloted(d, r, now, 1)
	if d.byVehicle || d.setpoint[0] != leftBefore || d.setpoint[1] != -40 {
		t.Errorf("after the right wheel's setpoint: byVehicle %v, setpoints %v", d.byVehicle, d.setpoint)
	}
}

// What a sensor does not know is not served: no reading is a 503, not a zero.
func TestASilentSensorIsNotServed(t *testing.T) {
	d, _ := testDrivetrain(t, true)
	left := &Traits{name: "Left", kind: "wheel", wheel: 0, dt: d}
	w := httptest.NewRecorder()
	left.speedService(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("a speed with no reading answered %d", w.Code)
	}
}

//-------------------------------------The configuration

func TestTheDefaultsAreAnActivityBot(t *testing.T) {
	c := defaultConfig()
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
	if v := c.MaxWheelRPM / 60 * c.WheelCircumference; math.Abs(v-0.347) > 0.001 {
		t.Errorf("the speed limit is %.3f m/s", v)
	}
	bad := defaultConfig()
	bad.Wheels[1].ControlGPIO = 17
	if bad.check() == nil {
		t.Error("a control wire on a GPIO without hardware PWM was accepted")
	}
	bad = defaultConfig()
	bad.Wheels[1].Side = "left"
	if bad.check() == nil {
		t.Error("two left wheels were accepted")
	}
}

func TestEachAssetOffersOnlyItsOwnServices(t *testing.T) {
	var all []components.Service
	for _, s := range initTemplate().ServicesMap {
		all = append(all, *s)
	}
	if got := servicesFor("wheel", all); len(got) != 4 || got["setpoint"] == nil || got["control"] != nil {
		t.Errorf("a wheel offers %d services", len(got))
	}
	if got := servicesFor("vehicle", all); len(got) != 6 || got["velocity"] == nil || got["speed"] != nil {
		t.Errorf("the vehicle offers %d services", len(got))
	}
}
