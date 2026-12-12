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
	"strings"
	"testing"
	"time"
)

var (
	pad    = caller{name: "gamer", known: true}
	auto   = caller{name: "driver", known: true}
	other  = caller{name: "painter", known: true}
	nobody = caller{}
)

func TestTheVehicleStartsStopped(t *testing.T) {
	h := newHelm([]string{"gamer"})
	if err := h.command(pad, time.Now()); err == nil {
		t.Error("a freshly started vehicle accepted a command")
	}
	if _, err := h.take(auto, time.Now()); err == nil {
		t.Error("a system without priority took control of a vehicle that had never been handed over")
	}
	if _, err := h.take(pad, time.Now()); err != nil {
		t.Errorf("the gamer could not take control at start: %v", err)
	}
}

// The handover: the person takes control, then gives it to the software.
func TestHandover(t *testing.T) {
	h := newHelm([]string{"gamer"})
	now := time.Now()
	h.take(pad, now)
	if err := h.command(auto, now); err == nil {
		t.Error("a system without control was obeyed")
	}
	if _, err := h.take(auto, now); err == nil {
		t.Error("a system without priority took control from the gamer")
	}
	if changed, err := h.release(pad); err != nil || !changed {
		t.Fatalf("the gamer could not release control: %v", err)
	}
	if h.stopped {
		t.Fatal("releasing control stopped the vehicle; it should be free to be taken")
	}
	if _, err := h.take(auto, now); err != nil {
		t.Fatalf("the driver could not take a released vehicle: %v", err)
	}
	if err := h.command(auto, now); err != nil {
		t.Errorf("the driver in control was refused: %v", err)
	}
	if err := h.command(pad, now); err == nil {
		t.Error("the gamer was obeyed without taking control back")
	}
}

func TestPriorityTakesOver(t *testing.T) {
	h := newHelm([]string{"gamer"})
	h.take(pad, time.Now())
	h.release(pad)
	h.take(auto, time.Now())
	if changed, err := h.take(pad, time.Now()); err != nil || !changed {
		t.Fatalf("the gamer could not take control from the driver: %v", err)
	}
	if err := h.command(auto, time.Now()); err == nil {
		t.Error("the driver was still obeyed after the gamer took over")
	}
}

func TestOnlyThePilotReleases(t *testing.T) {
	h := newHelm([]string{"gamer"})
	h.take(pad, time.Now())
	if _, err := h.release(auto); err == nil {
		t.Error("a system without control released it")
	}
	if !h.holds(pad) {
		t.Error("the gamer lost control to someone else's release")
	}
}

// Anyone may stop, a stop takes control from everyone, and the software it
// stopped cannot undo it.
func TestAStopIsNotUndoneByTheSoftwareItStopped(t *testing.T) {
	h := newHelm([]string{"gamer"})
	h.take(pad, time.Now())
	h.release(pad)
	h.take(auto, time.Now())

	h.stop(other, "stopped")
	if err := h.command(auto, time.Now()); err == nil {
		t.Error("the driver was obeyed after a stop")
	}
	if _, err := h.take(auto, time.Now()); err == nil {
		t.Error("the driver took control back after being stopped")
	}
	_, err := h.take(auto, time.Now())
	if err == nil || !strings.Contains(err.Error(), "painter") {
		t.Errorf("the refusal does not say who stopped it: %v", err)
	}
	if _, err := h.take(pad, time.Now()); err != nil {
		t.Errorf("the gamer could not take control after a stop: %v", err)
	}
}

// A stop from a system that is not driving still stops: the supervisor case.
func TestASupervisorStopsAVehicleItIsNotDriving(t *testing.T) {
	h := newHelm([]string{"gamer"})
	h.take(pad, time.Now())
	h.release(pad)
	h.take(auto, time.Now())
	h.stop(pad, "stopped")
	if !h.stopped || h.held {
		t.Error("a stop from the gamer did not stop a vehicle the driver had")
	}
}

func TestSilenceIsAStopNotAHandover(t *testing.T) {
	h := newHelm([]string{"gamer"})
	start := time.Now()
	h.take(pad, start)
	if h.silent(start.Add(400*time.Millisecond), 500*time.Millisecond) {
		t.Fatal("stopped before the limit")
	}
	h.command(pad, start.Add(400*time.Millisecond))
	if h.silent(start.Add(800*time.Millisecond), 500*time.Millisecond) {
		t.Fatal("a command did not reset the silence")
	}
	if !h.silent(start.Add(1000*time.Millisecond), 500*time.Millisecond) {
		t.Fatal("half a second of silence did not stop the vehicle")
	}
	if !h.stopped || h.held {
		t.Error("silence left someone in control")
	}
	if !strings.Contains(h.why, "gamer") {
		t.Errorf("the reason does not name who went silent: %q", h.why)
	}
	if _, err := h.take(auto, time.Now()); err == nil {
		t.Error("a system without priority took control after the pilot went silent")
	}
}

func TestUnidentifiedCallers(t *testing.T) {
	// A parallax360 with a certificate: a caller without one may only stop.
	h := newHelm([]string{"gamer"})
	if _, err := h.take(nobody, time.Now()); err == nil {
		t.Error("an unidentified caller took control of a certified parallax360")
	}
	h.take(pad, time.Now())
	h.stop(nobody, "stopped")
	if !h.stopped {
		t.Error("an unidentified caller could not stop the vehicle")
	}

	// A bench with no certificates at all: nobody can be told apart, so an
	// unidentified caller drives.
	bench := newHelm([]string{"gamer"})
	bench.anonymousPilot = true
	if _, err := bench.take(nobody, time.Now()); err != nil {
		t.Fatalf("an unidentified caller could not take control on a bench with no certificates: %v", err)
	}
	if err := bench.command(nobody, time.Now()); err != nil {
		t.Errorf("the unidentified pilot was refused: %v", err)
	}
}
