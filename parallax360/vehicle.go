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

// The services, as the loader offers them, so that whatever drives the loader
// (the gamer, the chauffeur) and whatever maps from its wheels (the
// cartographer) works with the ActivityBot by changing a detail in its own
// configuration.

import (
	"errors"
	"log"
	"math"
	"net/http"
	"time"

	"github.com/sdoque/mbaigo/forms"
	"github.com/sdoque/mbaigo/usecases"
)

const (
	unitRPM   = "<http://qudt.org/vocab/unit/REV-PER-MIN>"
	unitRev   = "<http://qudt.org/vocab/unit/REV>"
	unitMeter = "<http://qudt.org/vocab/unit/M>"
	unitMPerS = "<http://qudt.org/vocab/unit/M-PER-SEC>"
	unitPerM  = "<http://qudt.org/vocab/unit/PER-M>"
)

//-------------------------------------Control and stop

// controlService takes and releases control. GET answers 1 if the caller has
// it, so a pilot can find out whether it still does without trying to drive.
func (t *Traits) controlService(w http.ResponseWriter, r *http.Request) {
	d := t.dt
	c := d.callerOf(r)
	switch r.Method {
	case http.MethodGet:
		respond(w, d.controlForm(c))
	case http.MethodPut:
		sig, err := usecases.HTTPProcessSetRequest(w, r)
		if err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		var changed bool
		if sig.Value != 0 {
			previous, wasHeld := d.helm.owner, d.helm.held
			changed, err = d.helm.take(c, time.Now())
			if changed {
				d.clearSetpointsLocked()
				if wasHeld {
					log.Printf("parallax360: %s takes control from %s", c, previous)
				} else {
					log.Printf("parallax360: %s takes control", c)
				}
			}
		} else {
			changed, err = d.helm.release(c)
			if changed {
				d.clearSetpointsLocked()
				log.Printf("parallax360: %s releases control; the robot is free to be taken", c)
			}
		}
		d.mu.Unlock()
		if err != nil {
			refuse(w, err)
			return
		}
		respond(w, d.controlForm(c))
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

// stopService stops the robot for anyone who asks. It does not un-stop: that is
// done by taking control, which only a system with priority may do.
func (t *Traits) stopService(w http.ResponseWriter, r *http.Request) {
	d := t.dt
	c := d.callerOf(r)
	switch r.Method {
	case http.MethodGet:
		respond(w, d.stopForm())
	case http.MethodPut:
		sig, err := usecases.HTTPProcessSetRequest(w, r)
		if err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		if sig.Value == 0 {
			refuse(w, &refusal{"a stop is cleared by taking control, not by un-stopping"})
			return
		}
		d.mu.Lock()
		already := d.helm.stopped
		d.helm.stop(c, "stopped")
		d.haltLocked()
		d.mu.Unlock()
		if !already { // a pad sends one every cycle while the buttons are held
			log.Printf("parallax360: STOP from %s", c)
		}
		respond(w, d.stopForm())
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

func (d *drivetrain) controlForm(c caller) *forms.SignalA_v1a {
	d.mu.Lock()
	held := d.helm.holds(c)
	d.mu.Unlock()
	return signal(boolValue(held), "")
}

func (d *drivetrain) stopForm() *forms.SignalA_v1a {
	d.mu.Lock()
	stopped := d.helm.stopped
	d.mu.Unlock()
	return signal(boolValue(stopped), "")
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

//-------------------------------------Driving the robot

// velocityService takes the speed of the middle of the axle, in m/s, negative
// in reverse.
func (t *Traits) velocityService(w http.ResponseWriter, r *http.Request) {
	d := t.dt
	switch r.Method {
	case http.MethodGet:
		d.mu.Lock()
		v := d.velocity
		d.mu.Unlock()
		respond(w, signal(v, unitMPerS))
	case http.MethodPut:
		sig, err := usecases.HTTPProcessSetRequest(w, r)
		if err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		limit := d.maxWheelSpeed()
		v := math.Max(-limit, math.Min(limit, sig.Value))
		if err := d.command(d.callerOf(r), func() { d.velocity, d.byVehicle = v, true }); err != nil {
			refuse(w, err)
			return
		}
		respond(w, signal(v, unitMPerS))
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

// curvatureService takes the curvature of the middle of the axle's path, in
// 1/m, positive to the left.
func (t *Traits) curvatureService(w http.ResponseWriter, r *http.Request) {
	d := t.dt
	switch r.Method {
	case http.MethodGet:
		d.mu.Lock()
		k := d.curvature
		d.mu.Unlock()
		respond(w, signal(k, unitPerM))
	case http.MethodPut:
		sig, err := usecases.HTTPProcessSetRequest(w, r)
		if err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		limit := d.curvatureLimit()
		k := math.Max(-limit, math.Min(limit, sig.Value))
		if err := d.command(d.callerOf(r), func() { d.curvature, d.byVehicle = k, true }); err != nil {
			refuse(w, err)
			return
		}
		respond(w, signal(k, unitPerM))
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

// command applies set if c may drive now.
func (d *drivetrain) command(c caller, set func()) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.helm.command(c, time.Now()); err != nil {
		return err
	}
	set()
	return nil
}

func (t *Traits) speedLimitService(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method is not supported.", http.StatusNotFound)
		return
	}
	usecases.HTTPProcessGetRequest(w, r, signal(t.dt.maxWheelSpeed(), unitMPerS))
}

func (t *Traits) curvatureLimitService(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method is not supported.", http.StatusNotFound)
		return
	}
	usecases.HTTPProcessGetRequest(w, r, signal(t.dt.curvatureLimit(), unitPerM))
}

//-------------------------------------One wheel

// setpointService is a wheel's own command, forward rev/min. Setting it takes
// that wheel off the vehicle-level command; the other follows its own setpoint,
// which is what turning on the spot takes.
func (t *Traits) setpointService(w http.ResponseWriter, r *http.Request) {
	d := t.dt
	switch r.Method {
	case http.MethodGet:
		d.mu.Lock()
		v := d.setpoint[t.wheel]
		d.mu.Unlock()
		usecases.HTTPProcessGetRequest(w, r, signal(v, unitRPM))
	case http.MethodPut:
		sig, err := usecases.HTTPProcessSetRequest(w, r)
		if err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		limit := d.cfg.MaxWheelRPM
		v := math.Max(-limit, math.Min(limit, sig.Value))
		err = d.command(d.callerOf(r), func() {
			if d.byVehicle {
				// Off the vehicle's command, both wheels keep what it last
				// gave them, so the other one does not lurch.
				d.byVehicle = false
				d.velocity, d.curvature = 0, 0
			}
			d.setpoint[t.wheel] = v
		})
		if err != nil {
			refuse(w, err)
			return
		}
		if v != sig.Value {
			log.Printf("parallax360: %s asked for %.1f rev/min, clamped to %.1f", t.name, sig.Value, v)
		}
		respond(w, signal(v, unitRPM))
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

// measured answers what the wheel's feedback says, and 503 when it says
// nothing. The setpoint is no stand-in: a wheel that is not turning would be
// reported at full speed, and an odometry consumer would integrate it into a
// journey that never happened.
func (t *Traits) measured(w http.ResponseWriter, r *http.Request, form func(reading) *forms.SignalA_v1a) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method is not supported.", http.StatusNotFound)
		return
	}
	reading, fresh := t.dt.wheel(t.wheel, time.Now())
	if !fresh {
		http.Error(w, "no recent reading from this wheel's feedback sensor", http.StatusServiceUnavailable)
		return
	}
	usecases.HTTPProcessGetRequest(w, r, form(reading))
}

func (t *Traits) speedService(w http.ResponseWriter, r *http.Request) {
	t.measured(w, r, func(x reading) *forms.SignalA_v1a { return signalAt(x.rpm, unitRPM, x.at) })
}

func (t *Traits) travelService(w http.ResponseWriter, r *http.Request) {
	t.measured(w, r, func(x reading) *forms.SignalA_v1a { return signalAt(x.revs, unitRev, x.at) })
}

func (t *Traits) distanceService(w http.ResponseWriter, r *http.Request) {
	c := t.dt.cfg.WheelCircumference
	t.measured(w, r, func(x reading) *forms.SignalA_v1a { return signalAt(x.revs*c, unitMeter, x.at) })
}

//-------------------------------------Answers

// refuse answers a request the helm will not grant.
//
// 409 and not 403, deliberately. A consumer built on this framework reads 401
// and 403 as a stale credential and goes to fetch a new token, which would be
// wrong here: the caller's credential is fine, it is the robot's state that says
// no. 409 is a refusal a consumer keeps its binding through.
func refuse(w http.ResponseWriter, err error) {
	var r *refusal
	if errors.As(err, &r) {
		http.Error(w, r.reason, http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func respond(w http.ResponseWriter, f forms.Form) {
	body, err := usecases.Pack(f, "application/json")
	if err != nil {
		log.Printf("parallax360: packing response: %v", err)
		http.Error(w, "cannot encode the response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		log.Printf("parallax360: writing response: %v", err)
	}
}

func signal(v float64, unit string) *forms.SignalA_v1a {
	return signalAt(v, unit, time.Now())
}

// signalAt carries the time a measurement was made, not when it was asked
// for: a follower is sent the last sample again on every heartbeat, and the
// timestamp is how it tells a wheel standing still from a sensor gone quiet.
func signalAt(v float64, unit string, at time.Time) *forms.SignalA_v1a {
	f := &forms.SignalA_v1a{}
	f.NewForm()
	f.Value = v
	f.Unit = unit
	f.Timestamp = at
	return f
}
