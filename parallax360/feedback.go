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

// What the Feedback 360° servo's yellow wire says, turned into how far the
// wheel has turned.
//
// The servo's Hall-effect sensor puts out a 3.3 V PWM signal at 910 Hz (a
// period of about 1.1 ms, ±5 %) whose duty cycle is the shaft's angle: 2.9 % at
// the origin, rising to 97.1 % approaching one clockwise revolution (Parallax,
// Feedback 360° High-Speed Servo #900-00360, v1.2, pages 2 to 4). The kernel
// timestamps every edge (gpio_linux.go); this file pairs them into cycles,
// cycles into angles, and angles into revolutions that do not wrap.

import (
	"math"
	"sync"
	"time"
)

const (
	// The duty cycles at the two ends of a revolution, and the divisor
	// Parallax's formula uses between them: (dc - min) / (max - min + 1), in
	// tenths of a percent, so 0.943 here (page 4).
	dutyMin  = 0.029
	dutySpan = 0.971 - 0.029 + 0.001

	// A cycle outside this window is not one: an edge was missed, or two
	// were merged. Parallax's own example accepts 1000 to 1200 µs (page 5),
	// round the nominal 1099 µs.
	cycleMinNs = 1_000_000 // 1000 µs
	cycleMaxNs = 1_200_000 // 1200 µs

	// fastestRevPerS is faster than the servo can turn (140 rev/min at 6 V
	// with no load, ±15), for judging whether a step between two angles is
	// a turn or a glitch.
	fastestRevPerS = 180.0 / 60
	// glitchMargin is how far an angle may jump beyond what the wheel could
	// have turned, a few degrees of timing noise.
	glitchMargin = 0.02
	// resyncAfter is how many angles in a row may be refused before the next
	// is believed anyway: one late interrupt is a glitch, five in a row is the
	// wheel being somewhere else.
	resyncAfter = 5

	historyLen = 256 // about 280 ms of samples
)

// wheelFeedback is one servo's angle sensor, decoded.
type wheelFeedback struct {
	mu sync.Mutex

	// The edge being paired: a rise, then a fall, then the next rise makes a
	// cycle. The line's sequence numbers say whether any edge was lost in
	// between, which a timestamp alone cannot.
	rise, fall         uint64 // ns, CLOCK_MONOTONIC
	riseSeq, fallSeq   uint32
	haveRise, haveFall bool

	// The shaft, in revolutions counterclockwise seen facing the horn, since
	// this system started, never wrapping.
	have     bool
	frac     float64 // the last angle, 0 to 1 of a revolution, counterclockwise
	revs     float64
	lastNs   uint64
	at       time.Time // when the last angle arrived
	rejected int

	history [historyLen]sample
	next    int
	count   int
}

type sample struct {
	ns   uint64
	revs float64
}

// edge takes one edge of the feedback signal.
func (w *wheelFeedback) edge(rising bool, ns uint64, seq uint32, arrived time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !rising {
		// A fall belongs to the rise just before it, or to nothing.
		w.haveFall = w.haveRise && seq == w.riseSeq+1
		w.fall, w.fallSeq = ns, seq
		return
	}
	if w.haveRise && w.haveFall && seq == w.fallSeq+1 {
		high, cycle := w.fall-w.rise, ns-w.rise
		if cycle >= cycleMinNs && cycle <= cycleMaxNs {
			w.angleLocked(float64(high)/float64(cycle), ns, arrived)
		}
	}
	w.rise, w.riseSeq, w.haveRise, w.haveFall = ns, seq, true, false
}

// angleLocked takes one cycle's duty and moves the count of revolutions.
func (w *wheelFeedback) angleLocked(duty float64, ns uint64, arrived time.Time) {
	cw := (duty - dutyMin) / dutySpan
	cw = math.Max(0, math.Min(cw, 1))
	// Counterclockwise is positive, as Parallax's own code has it (page 5),
	// so that it agrees with the control signal, where a pulse above 1500 µs
	// turns the shaft counterclockwise.
	ccw := math.Mod(1-cw, 1)

	if !w.have {
		w.have, w.frac, w.lastNs, w.at = true, ccw, ns, arrived
		w.pushLocked(ns)
		return
	}
	// The shortest way round from the last angle: at 140 rev/min the shaft
	// turns 0.003 of a revolution in a cycle, so a step of half a turn is
	// always a crossing of the origin, never a turn.
	d := ccw - w.frac
	if d > 0.5 {
		d--
	} else if d < -0.5 {
		d++
	}
	elapsed := float64(ns-w.lastNs) / 1e9
	if math.Abs(d) > glitchMargin+fastestRevPerS*elapsed && w.rejected < resyncAfter {
		w.rejected++
		return
	}
	w.rejected = 0
	w.revs += d
	w.frac, w.lastNs, w.at = ccw, ns, arrived
	w.pushLocked(ns)
}

func (w *wheelFeedback) pushLocked(ns uint64) {
	w.history[w.next] = sample{ns: ns, revs: w.revs}
	w.next = (w.next + 1) % historyLen
	if w.count < historyLen {
		w.count++
	}
}

// reading is what the sensor last said, in the shaft's own sense.
type reading struct {
	revs float64   // counterclockwise revolutions since start
	rpm  float64   // counterclockwise, over the last speedWindow
	at   time.Time // when the newest angle arrived
}

// speedWindow is how far back the speed is measured over. Long enough that a
// few microseconds of interrupt jitter on each edge, a degree of angle, is a
// small part of what the wheel turned; short enough to follow the wheel.
const speedWindow = 50 * time.Millisecond

// latest returns the newest reading, and false if there has been none.
func (w *wheelFeedback) latest() (reading, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.have {
		return reading{}, false
	}
	r := reading{revs: w.revs, at: w.at}
	newest := w.history[(w.next+historyLen-1)%historyLen]
	for i := 2; i <= w.count; i++ {
		old := w.history[(w.next+historyLen-i)%historyLen]
		dt := float64(newest.ns-old.ns) / 1e9
		if dt >= speedWindow.Seconds() || i == w.count {
			if dt > 0 {
				r.rpm = (newest.revs - old.revs) / dt * 60
			}
			break
		}
	}
	return r, true
}
