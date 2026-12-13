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
	"math"
	"testing"
	"time"
)

// sensor makes the edges a Feedback 360° puts out: a 910 Hz signal whose duty
// is the shaft's clockwise angle, 2.9 % at the origin to 97.1 % a revolution
// on (#900-00360 v1.2, page 3).
type sensor struct {
	ns     uint64
	seq    uint32
	period uint64
}

func newSensor() *sensor { return &sensor{ns: 1_000_000_000, period: 1_098_901} } // 1/910 Hz

// cycle emits one period for a shaft at ccw revolutions counterclockwise.
func (s *sensor) cycle(w *wheelFeedback, ccw float64, at time.Time) {
	cw := math.Mod(-ccw, 1)
	if cw < 0 {
		cw++
	}
	high := uint64((dutyMin + cw*dutySpan) * float64(s.period))
	s.seq++
	w.edge(true, s.ns, s.seq, at)
	s.seq++
	w.edge(false, s.ns+high, s.seq, at)
	s.ns += s.period
}

// close emits the rise that completes the last cycle.
func (s *sensor) close(w *wheelFeedback, at time.Time) {
	s.seq++
	w.edge(true, s.ns, s.seq, at)
}

// A shaft turning steadily counterclockwise, through the origin several
// times, is counted in whole revolutions that do not wrap, at its speed.
func TestTheAngleIsUnwrappedIntoRevolutions(t *testing.T) {
	w, s, at := &wheelFeedback{}, newSensor(), time.Now()
	const rpm = 60.0
	perCycle := rpm / 60 * float64(s.period) / 1e9
	ccw := 0.25
	for i := 0; i < 3000; i++ { // 3.3 s, 3.3 revolutions
		s.cycle(w, ccw, at)
		ccw += perCycle
	}
	s.close(w, at)
	r, ok := w.latest()
	if !ok {
		t.Fatal("no reading")
	}
	turned := ccw - perCycle - 0.25
	if math.Abs(r.revs-turned) > 0.005 {
		t.Errorf("counted %.4f revolutions, the shaft turned %.4f", r.revs, turned)
	}
	if math.Abs(r.rpm-rpm) > 0.5 {
		t.Errorf("measured %.2f rev/min, want %.0f", r.rpm, rpm)
	}
}

// Clockwise is negative, as on the control signal, where a pulse below 1500
// µs turns the shaft clockwise.
func TestClockwiseIsNegative(t *testing.T) {
	w, s, at := &wheelFeedback{}, newSensor(), time.Now()
	ccw := 0.1
	for i := 0; i < 1000; i++ {
		s.cycle(w, ccw, at)
		ccw -= 0.001
	}
	s.close(w, at)
	if r, _ := w.latest(); r.revs > -0.9 || r.rpm >= 0 {
		t.Errorf("a shaft turning clockwise read %.3f revolutions at %.1f rev/min", r.revs, r.rpm)
	}
}

// A lost edge must not make a cycle out of the pieces of two: a rise before a
// crossing of the origin and a fall after it would read as half a turn.
func TestALostEdgeIsNotACycle(t *testing.T) {
	w, s, at := &wheelFeedback{}, newSensor(), time.Now()
	s.cycle(w, 0.5, at)
	s.cycle(w, 0.5, at)
	before, _ := w.latest()

	s.seq++ // a rise the kernel dropped: the line's sequence skips one
	s.seq++
	w.edge(false, s.ns+50_000, s.seq, at) // a fall for a duty of 0.045, nearly a turn on
	s.ns += s.period
	s.close(w, at)

	after, _ := w.latest()
	if after.revs != before.revs {
		t.Errorf("a cycle with an edge missing moved the count from %.3f to %.3f", before.revs, after.revs)
	}
}

// One late interrupt is a glitch and is refused; the wheel being somewhere
// else is believed after a few.
func TestAGlitchIsRefusedAndAMoveIsBelievedAfterAFew(t *testing.T) {
	w, s, at := &wheelFeedback{}, newSensor(), time.Now()
	for i := 0; i < 10; i++ {
		s.cycle(w, 0.2, at)
	}
	s.cycle(w, 0.4, at) // a fifth of a turn in a millisecond: no servo does that
	s.cycle(w, 0.2, at)
	s.close(w, at)
	if r, _ := w.latest(); math.Abs(r.revs) > 1e-3 {
		t.Errorf("a single glitch moved the count to %.3f", r.revs)
	}
	for i := 0; i < resyncAfter+2; i++ {
		s.cycle(w, 0.4, at)
	}
	s.close(w, at)
	if r, _ := w.latest(); math.Abs(r.revs-0.2) > 1e-3 {
		t.Errorf("after %d readings at the new angle the count is %.3f, want 0.2", resyncAfter+2, r.revs)
	}
}

// A cycle far from 1.1 ms is not the sensor's.
func TestACycleOfTheWrongLengthIsIgnored(t *testing.T) {
	w, s, at := &wheelFeedback{}, newSensor(), time.Now()
	s.period = 2_000_000
	s.cycle(w, 0.3, at)
	s.cycle(w, 0.3, at)
	s.close(w, at)
	if _, ok := w.latest(); ok {
		t.Error("a 2 ms cycle was taken for a reading")
	}
}
