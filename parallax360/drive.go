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
	"fmt"
	"log"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/usecases"
)

//-------------------------------------The vehicle's geometry

// wheelSpeeds is what each wheel must do, in m/s, for the middle of the axle to
// go at v along a path of curvature kappa, positive to the left (ISO 8855).
//
// The left wheel is on the inside of a left turn, a track's half-width nearer
// the center, so it rolls 1 - kappa*track/2 of the way the middle does, and the
// right wheel 1 + kappa*track/2. When the outer wheel would be faster than
// maxWheel both are slowed together, so the curvature is kept and only the speed
// is given up: a robot asked for too much still goes where it was steered.
func wheelSpeeds(v, kappa, track, maxWheel float64) (left, right float64) {
	left, right = v*(1-kappa*track/2), v*(1+kappa*track/2)
	if m := math.Max(math.Abs(left), math.Abs(right)); m > maxWheel {
		left, right = left*maxWheel/m, right*maxWheel/m
	}
	return left, right
}

//-------------------------------------One wheel's speed loop

const (
	// maxLag is how far a wheel may fall behind where it should be before the
	// target waits for it: a wheel that cannot keep up is not then asked to
	// make up all of it at once when it can.
	maxLag = 0.05 // revolutions, 18°
	// The wrong-way watchdog acts on a wheel asked for at least wrongWayRPM
	// and measured turning the other way at least that fast, for wrongWayFor.
	wrongWayRPM = 15
	wrongWayFor = 300 * time.Millisecond
	// maxIntegralRPM is the most the integral may add: more than any servo
	// falls short of the table by, less than would run it away.
	maxIntegralRPM = 40.0
)

// wheelLoop makes one wheel turn at its target.
//
// It follows a position rather than a speed. A reference angle advances at the
// ramped target speed, and the pulse is the speed the datasheet says the target
// takes, corrected by how far the wheel is behind or ahead of the reference.
// Both wheels then roll the distance asked of them, not merely about the right
// speed, which is what keeps a robot told to go straight going straight: two
// speed loops that are each a little off add up to a heading that drifts.
//
// The correction is proportional and integral. Proportional alone leaves each
// wheel a steady distance behind, as far as it takes to make up what the
// datasheet's speed gets wrong for that servo, and two servos get it wrong by
// different amounts: in the test with servos 16 % and 11 % weaker than the
// table, a lasting 1.3° of heading. The integral is what learns each servo's
// own shortfall and lets the lag go to zero.
type wheelLoop struct {
	ramped   float64 // forward rev/min, the target after the ramp
	ref      float64 // forward revolutions the wheel should be at
	integral float64 // revolution-seconds of lag
	tracking bool

	lagSince   time.Time
	wrongSince time.Time
}

// step is one cycle: the forward rev/min to command, and why the wheel must be
// stopped, if it must.
func (l *wheelLoop) step(target float64, pos, rpm float64, now time.Time, dt float64, cfg Config) (float64, string) {
	accel := cfg.AccelRPMPerSecond * dt
	l.ramped += math.Max(-accel, math.Min(accel, target-l.ramped))

	if l.ramped == 0 && target == 0 {
		// At rest: nothing commanded, and nothing held. Holding a position
		// against the deadband makes the servo buzz back and forth about it.
		// What the integral learned is kept for the next start.
		l.tracking = false
		l.lagSince, l.wrongSince = time.Time{}, time.Time{}
		return 0, ""
	}
	if !l.tracking {
		l.ref, l.tracking = pos, true
	}
	l.ref += l.ramped / 60 * dt

	lag := l.ref - pos
	held := math.Abs(lag) >= maxLag
	if held {
		l.ref = pos + math.Copysign(maxLag, lag)
		lag = l.ref - pos
		if l.lagSince.IsZero() {
			l.lagSince = now
		}
		if now.Sub(l.lagSince) >= time.Duration(cfg.StallMs)*time.Millisecond {
			return 0, fmt.Sprintf("it has been held back for %d ms (stalled, blocked, or its feedback wire is not the one for this wheel)", cfg.StallMs)
		}
	} else {
		l.lagSince = time.Time{}
	}

	if math.Abs(l.ramped) >= wrongWayRPM && rpm*math.Copysign(1, l.ramped) <= -wrongWayRPM {
		if l.wrongSince.IsZero() {
			l.wrongSince = now
		}
		if now.Sub(l.wrongSince) >= wrongWayFor {
			return 0, "it turns against its command (its feedback wire is on the other wheel's GPIO, or the servo is not a Feedback 360°)"
		}
	} else {
		l.wrongSince = time.Time{}
	}

	// Not while held back: what a blocked wheel adds up is not the servo's
	// shortfall, and would fling it forward when it comes free.
	if !held {
		l.integral += lag * dt
		limit := maxIntegralRPM / 60.0 / math.Max(cfg.IntegralGain, 1e-9)
		l.integral = math.Max(-limit, math.Min(limit, l.integral))
	}
	out := l.ramped + (cfg.PositionGain*lag+cfg.IntegralGain*l.integral)*60
	return math.Max(-cfg.Servo.RPMAtFull, math.Min(cfg.Servo.RPMAtFull, out)), ""
}

//-------------------------------------The drivetrain

// drivetrain is what the three assets share: the two servos and their
// feedback, who has control, and the loop that keeps the pulses current.
type drivetrain struct {
	cfg Config
	sys *components.System
	out pulser
	fb  []*wheelFeedback

	mu        sync.Mutex
	helm      *helm
	setpoint  []float64 // forward rev/min per wheel
	velocity  float64   // m/s, of the middle of the axle
	curvature float64   // 1/m, positive to the left
	byVehicle bool      // the wheels follow velocity and curvature
	loops     []wheelLoop
	pulses    []int // the last pulse written to each wheel, µs
	cycles    int

	assets []*components.UnitAsset // the wheels, in configuration order, for publishing
}

func newDrivetrain(cfg Config, sys *components.System, out pulser) *drivetrain {
	n := len(cfg.Wheels)
	d := &drivetrain{
		cfg:      cfg,
		sys:      sys,
		out:      out,
		helm:     newHelm(cfg.Priority),
		setpoint: make([]float64, n),
		loops:    make([]wheelLoop, n),
		pulses:   make([]int, n),
		assets:   make([]*components.UnitAsset, n),
	}
	for i := range cfg.Wheels {
		d.fb = append(d.fb, &wheelFeedback{})
		d.pulses[i] = cfg.Servo.StopUS
	}
	return d
}

// forwardSign is +1 if the wheel rolls forward when its shaft turns
// counterclockwise, seen facing the horn.
func (d *drivetrain) forwardSign(i int) float64 {
	if d.cfg.Wheels[i].Forward == "clockwise" {
		return -1
	}
	return 1
}

// wheel is what a wheel is measured to do, forward: revolutions since start and
// rev/min. fresh is false when the feedback has gone quiet.
func (d *drivetrain) wheel(i int, now time.Time) (r reading, fresh bool) {
	r, ok := d.fb[i].latest()
	if !ok {
		return reading{}, false
	}
	s := d.forwardSign(i)
	r.revs, r.rpm = s*r.revs, s*r.rpm
	return r, now.Sub(r.at) <= time.Duration(d.cfg.FeedbackStaleMs)*time.Millisecond
}

const cycle = 20 * time.Millisecond // one control pulse

// run keeps the pulses current, once a control period.
func (d *drivetrain) run(ctx context.Context) {
	tick := time.NewTicker(cycle)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			d.step(now, now.Sub(last).Seconds())
			last = now
		}
	}
}

// step is one cycle: the safety stop, the vehicle's command turned into the
// wheels', each wheel's loop and watchdogs, and the pulses written.
func (d *drivetrain) step(now time.Time, dt float64) {
	d.mu.Lock()
	if d.helm.silent(now, time.Duration(d.cfg.SafetyStopMs)*time.Millisecond) {
		log.Printf("parallax360: stopped — %s", d.helm.why)
		d.haltLocked()
	}
	if d.byVehicle && !d.helm.stopped {
		left, right := wheelSpeeds(d.velocity, d.curvature, d.cfg.Track, d.maxWheelSpeed())
		for i, w := range d.cfg.Wheels {
			v := left
			if w.Side == "right" {
				v = right
			}
			d.setpoint[i] = v / d.cfg.WheelCircumference * 60
		}
	}

	pulses := make([]int, len(d.cfg.Wheels))
	for i, w := range d.cfg.Wheels {
		target := 0.0
		if !d.helm.stopped {
			target = d.setpoint[i]
		}
		r, fresh := d.wheel(i, now)
		loop := &d.loops[i]
		if !fresh && (target != 0 || loop.ramped != 0) {
			d.faultLocked(fmt.Sprintf("the %s wheel's feedback has said nothing for %d ms", w.Name, d.cfg.FeedbackStaleMs))
			break
		}
		out, fault := loop.step(target, r.revs, r.rpm, now, dt, d.cfg)
		if fault != "" {
			d.faultLocked(fmt.Sprintf("the %s wheel stopped the vehicle: %s", w.Name, fault))
			break
		}
		pulses[i] = d.cfg.Servo.pulse(d.forwardSign(i) * out)
	}
	if d.helm.stopped {
		for i := range pulses {
			pulses[i] = d.cfg.Servo.StopUS
		}
	}
	var changed []int
	for i, p := range pulses {
		if p != d.pulses[i] {
			d.pulses[i] = p
			changed = append(changed, i)
		}
	}
	d.cycles++
	publish := d.cycles%5 == 0 // ten times a second
	d.mu.Unlock()

	for _, i := range changed {
		if err := d.out.setPulse(i, pulses[i]); err != nil {
			log.Printf("parallax360: %s wheel: %v", d.cfg.Wheels[i].Name, err)
		}
	}
	if publish {
		d.publish(now)
	}
}

// faultLocked stops the vehicle for something it found itself. Taking control
// again is what clears it: that is someone deciding the robot is fit to drive.
// Caller holds the lock.
func (d *drivetrain) faultLocked(why string) {
	if !d.helm.stopped {
		log.Printf("parallax360: STOP — %s; take control again to drive", why)
	}
	d.helm.stop(caller{name: "parallax360's watchdog", known: true}, why)
	d.haltLocked()
}

// haltLocked stops at once, skipping the ramp: a stop that ramped would roll on
// for the ramp's length. Caller holds the lock.
func (d *drivetrain) haltLocked() {
	d.clearSetpointsLocked()
	for i := range d.loops {
		d.loops[i] = wheelLoop{}
	}
}

// clearSetpointsLocked zeroes what is asked for and keeps the ramp, for a
// handover: the robot comes to rest at the normal rate. Caller holds the lock.
func (d *drivetrain) clearSetpointsLocked() {
	for i := range d.setpoint {
		d.setpoint[i] = 0
	}
	d.velocity, d.curvature, d.byVehicle = 0, 0, false
}

// maxWheelSpeed is the fastest a wheel is driven, in m/s.
func (d *drivetrain) maxWheelSpeed() float64 {
	return d.cfg.MaxWheelRPM / 60 * d.cfg.WheelCircumference
}

// curvatureLimit is the tightest curve accepted: by default the one about the
// inner wheel, which then stands still. Tighter, the inner wheel turns
// backwards, and the robot spins rather than drives.
func (d *drivetrain) curvatureLimit() float64 {
	return d.cfg.MaxCurvature
}

// callerOf names who sent a request, and brings the helm up to date with
// whether this system can tell callers apart at all.
func (d *drivetrain) callerOf(r *http.Request) caller {
	certified := false
	select {
	case <-usecases.EnsureCertReady(d.sys):
		certified = true
	default:
	}
	d.mu.Lock()
	if d.helm.anonymousPilot == certified { // it changed
		d.helm.anonymousPilot = !certified
		if !certified {
			log.Println("parallax360: this system holds no certificate, so callers cannot be told apart; " +
				"anyone may take control and control protects nothing")
		}
	}
	d.mu.Unlock()
	if cn, ok := usecases.PeerCN(r); ok {
		return caller{name: cn, known: true}
	}
	return caller{}
}

// stopAll puts both servos at the stop pulse, for shutdown.
func (d *drivetrain) stopAll() {
	d.mu.Lock()
	d.haltLocked()
	d.mu.Unlock()
	for i := range d.cfg.Wheels {
		_ = d.out.setPulse(i, d.cfg.Servo.StopUS)
	}
}

// publish hands each wheel's measurements to its followers.
func (d *drivetrain) publish(now time.Time) {
	for i, ua := range d.assets {
		if ua == nil {
			continue
		}
		r, fresh := d.wheel(i, now)
		if !fresh {
			continue
		}
		usecases.Publish(ua, "speed", signalAt(r.rpm, unitRPM, r.at))
		usecases.Publish(ua, "travel", signalAt(r.revs, unitRev, r.at))
		usecases.Publish(ua, "distance", signalAt(r.revs*d.cfg.WheelCircumference, unitMeter, r.at))
	}
}
