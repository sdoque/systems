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
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/usecases"
)

//-------------------------------------Configuration

// WheelSpec is one servo: where it is wired, and which way is forward.
type WheelSpec struct {
	Name string `json:"name"`
	// NodeID numbers the wheel as the loader numbers its motors, so a consumer
	// that picks a wheel by NodeID (the cartographer, by default 1 and 2 for
	// the left and right of the front axle) finds it here unchanged.
	NodeID       int    `json:"nodeID"`
	Side         string `json:"side"`         // "left" or "right"
	ControlGPIO  int    `json:"controlGPIO"`  // white wire: 12, 13, 18 or 19
	FeedbackGPIO int    `json:"feedbackGPIO"` // yellow wire: any free GPIO
	// Forward is which way the shaft turns, seen facing its horn, when the
	// wheel rolls the robot forward. The two servos face away from each
	// other, so on an ActivityBot they turn opposite ways.
	Forward string `json:"forward"` // "counterclockwise" or "clockwise"
}

// Config is what the operator may set. Every field has a working default for
// an ActivityBot 360°.
type Config struct {
	Wheels []WheelSpec `json:"wheels"`

	// Parallax's figures for the ActivityBot 360°: a tire rolls 208 mm a
	// turn, and the wheels are 105.8 mm apart, "but that will vary slightly
	// with the shape of each aluminum chassis and also with how the servos
	// are mounted" (learn.parallax.com, Calibrate the ActivityBot 360°).
	WheelCircumference float64 `json:"wheelCircumferenceMeters"`
	Track              float64 `json:"trackMeters"`

	// MaxWheelRPM is the fastest a wheel is driven. The servo reaches 140
	// rev/min at 6 V with no load and Parallax rates it for 120 under
	// feedback control; less than that leaves the speed loop room to catch
	// up when the battery is low or the floor rough.
	MaxWheelRPM float64 `json:"maxWheelRPM"`
	// MaxCurvature is the tightest curve accepted, in 1/m. The default, two
	// over the track, is a turn about the inner wheel.
	MaxCurvature      float64 `json:"maxCurvature"`
	AccelRPMPerSecond float64 `json:"accelRPMPerSecond"`
	// PositionGain is how hard a wheel is pushed back to where it should be,
	// per second: a wheel a tenth of a turn behind is driven this many tenths
	// of a turn a second faster.
	PositionGain float64 `json:"positionGainPerSecond"`
	// IntegralGain is how fast a lasting lag is made up, per second squared:
	// what learns each servo's own difference from the datasheet.
	IntegralGain float64 `json:"integralGainPerSecondSquared"`

	// SafetyStopMs is how long the system in control may say nothing before
	// the robot stops.
	SafetyStopMs int `json:"safetyStopMs"`
	// FeedbackStaleMs is how old a wheel's angle may be and still count. The
	// sensor speaks 910 times a second, so this is a hundred missed readings.
	FeedbackStaleMs int `json:"feedbackStaleMs"`
	// StallMs is how long a wheel may be held back before the robot stops.
	StallMs int `json:"stallMs"`
	// Priority names the systems that may take control from anyone, and the
	// only ones that may take it after a stop. See helm.go.
	Priority []string `json:"priority"`

	Servo ServoModel `json:"servo"`
}

func defaultConfig() Config {
	return Config{
		Wheels: []WheelSpec{
			{Name: "Left", NodeID: 1, Side: "left", ControlGPIO: 18, FeedbackGPIO: 23, Forward: "counterclockwise"},
			{Name: "Right", NodeID: 2, Side: "right", ControlGPIO: 19, FeedbackGPIO: 24, Forward: "clockwise"},
		},
		WheelCircumference: 0.208,
		Track:              0.1058,
		MaxWheelRPM:        100,
		MaxCurvature:       18.9, // 2 / 0.1058, about the inner wheel
		AccelRPMPerSecond:  300,
		PositionGain:       6,
		IntegralGain:       6,
		SafetyStopMs:       500,
		FeedbackStaleMs:    100,
		StallMs:            1000,
		Priority:           []string{"gamer"},
		Servo:              defaultServo(),
	}
}

// check refuses a configuration the robot cannot be driven by.
func (c Config) check() error {
	if len(c.Wheels) != 2 {
		return fmt.Errorf("%d wheels configured; a differential drive has two", len(c.Wheels))
	}
	sides := map[string]bool{}
	for _, w := range c.Wheels {
		if w.Side != "left" && w.Side != "right" {
			return fmt.Errorf("wheel %s: side is %q, not left or right", w.Name, w.Side)
		}
		if w.Forward != "counterclockwise" && w.Forward != "clockwise" {
			return fmt.Errorf("wheel %s: forward is %q, not counterclockwise or clockwise", w.Name, w.Forward)
		}
		if _, err := rp1Channel(w.ControlGPIO); err != nil {
			return fmt.Errorf("wheel %s: %w", w.Name, err)
		}
		sides[w.Side] = true
	}
	if !sides["left"] || !sides["right"] {
		return fmt.Errorf("the two wheels must be one left and one right")
	}
	if c.Wheels[0].ControlGPIO == c.Wheels[1].ControlGPIO || c.Wheels[0].FeedbackGPIO == c.Wheels[1].FeedbackGPIO {
		return fmt.Errorf("the two wheels share a GPIO")
	}
	if c.WheelCircumference <= 0 || c.Track <= 0 || c.MaxWheelRPM <= 0 || c.MaxCurvature <= 0 ||
		c.AccelRPMPerSecond <= 0 || c.PositionGain < 0 || c.IntegralGain < 0 {
		return fmt.Errorf("the geometry and limits must be positive")
	}
	if c.Servo.RPMAtFull <= 0 || c.Servo.FullUS <= c.Servo.DeadbandUS || c.Servo.StopUS <= c.Servo.FullUS {
		return fmt.Errorf("the servo model is not one a pulse can be worked out from")
	}
	return nil
}

// applyDefaults fills what a configuration leaves out.
func applyDefaults(c *Config) {
	d := defaultConfig()
	if len(c.Wheels) == 0 {
		c.Wheels = d.Wheels
	}
	if c.WheelCircumference <= 0 {
		c.WheelCircumference = d.WheelCircumference
	}
	if c.Track <= 0 {
		c.Track = d.Track
	}
	if c.MaxWheelRPM <= 0 {
		c.MaxWheelRPM = d.MaxWheelRPM
	}
	if c.MaxCurvature <= 0 {
		c.MaxCurvature = 2 / c.Track
	}
	if c.AccelRPMPerSecond <= 0 {
		c.AccelRPMPerSecond = d.AccelRPMPerSecond
	}
	if c.PositionGain <= 0 {
		c.PositionGain = d.PositionGain
	}
	if c.IntegralGain <= 0 {
		c.IntegralGain = d.IntegralGain
	}
	if c.SafetyStopMs <= 0 {
		c.SafetyStopMs = d.SafetyStopMs
	}
	if c.FeedbackStaleMs <= 0 {
		c.FeedbackStaleMs = d.FeedbackStaleMs
	}
	if c.StallMs <= 0 {
		c.StallMs = d.StallMs
	}
	if c.Servo == (ServoModel{}) {
		c.Servo = d.Servo
	}
}

//-------------------------------------The assets

// Traits is one asset, a wheel or the vehicle, and what a handler is given.
type Traits struct {
	name  string
	kind  string // "wheel" or "vehicle"
	wheel int    // the wheel's index in the configuration
	dt    *drivetrain
}

var assetServices = map[string][]string{
	"wheel":   {"setpoint", "speed", "travel", "distance"},
	"vehicle": {"control", "stop", "velocity", "curvature", "speedLimit", "curvatureLimit"},
}

// servicesFor keeps the services an asset can answer. Every asset is built
// from the one configured list, and a service registered that cannot answer is
// worse than one never offered.
func servicesFor(kind string, configured []components.Service) components.Services {
	svcs := usecases.MakeServiceMap(configured)
	for name := range svcs {
		if !slices.Contains(assetServices[kind], name) {
			delete(svcs, name)
		}
	}
	return svcs
}

//-------------------------------------Instantiate a unit asset template

func initTemplate() *components.UnitAsset {
	svc := func(def string, unit, kind string, methods []string, subscribable bool, description string) *components.Service {
		details := map[string][]string{"Forms": {"SignalA_v1a"}, "Methods": methods}
		if unit != "" {
			details["Unit"] = []string{unit}
		}
		if kind != "" {
			details["QuantityKind"] = []string{kind}
		}
		s := &components.Service{Definition: def, SubPath: def, Details: details, RegPeriod: 30, Description: description}
		if subscribable {
			// A reading that does not change is not sent, so a wheel standing
			// still is heard from at the heartbeat, and the timestamp it
			// carries is what tells it from a sensor gone quiet.
			s.RegPeriod, s.SubscribeAble, s.Heartbeat = 2, true, 1
		}
		return s
	}
	get, getPut := components.HTTPMethods("GET"), components.HTTPMethods("GET", "PUT")
	qk := "<http://qudt.org/vocab/quantitykind/"
	services := []*components.Service{
		svc("setpoint", unitRPM, "", getPut, false, "what this wheel is commanded to (GET), or commands it (PUT), in rev/min forward; needs control"),
		svc("speed", unitRPM, qk+"AngularVelocity>", get, true, "the speed this wheel is measured to turn, forward, from its servo's angle sensor"),
		svc("travel", unitRev, "", get, true, "revolutions this wheel has turned forward since parallax360 started"),
		svc("distance", unitMeter, qk+"Length>", get, true, "meters this wheel has rolled forward since parallax360 started"),
		svc("velocity", unitMPerS, qk+"Velocity>", getPut, false, "the speed of the middle of the axle, negative in reverse; PUT commands it, and needs control"),
		svc("curvature", unitPerM, "", getPut, false, "the curvature of the middle of the axle's path, positive to the left (ISO 8855); PUT commands it, and needs control"),
		svc("speedLimit", unitMPerS, "", get, false, "the largest velocity this robot will accept"),
		svc("curvatureLimit", unitPerM, "", get, false, "the tightest curvature this robot will accept, either way"),
		svc("control", "", "", getPut, false, "PUT 1 to take control of the robot, 0 to release it; GET says whether the caller has it"),
		svc("stop", "", "", getPut, false, "PUT 1 to stop the robot, whoever has control; GET says whether it is stopped"),
	}
	m := components.Services{}
	for _, s := range services {
		m[s.SubPath] = s
	}
	cfg := defaultConfig()
	return &components.UnitAsset{
		Name:        "Drivetrain",
		Mission:     components.MissionActuation,
		Mobility:    components.MobilityFixed, // it needs this Pi's pins
		Details:     map[string][]string{"Model": {"activitybot360"}, "FunctionalLocation": {"ActivityBot"}},
		ServicesMap: m,
		Traits:      &cfg,
	}
}

//-------------------------------------Instantiate the unit assets

// newResource turns the one configured asset into one per wheel and one for the
// vehicle, as the loader does: the operator describes the robot once.
func newResource(configuredAsset usecases.ConfigurableAsset, sys *components.System) ([]*components.UnitAsset, func()) {
	cfg := Config{}
	if len(configuredAsset.Traits) > 0 {
		if err := json.Unmarshal(configuredAsset.Traits[0], &cfg); err != nil {
			log.Fatalf("parallax360: cannot parse traits: %v", err)
		}
	}
	applyDefaults(&cfg)
	if err := cfg.check(); err != nil {
		log.Fatalf("parallax360: %v", err)
	}
	configured := usecases.MakeServiceMap(configuredAsset.Services)
	for _, list := range assetServices {
		for _, name := range list {
			if _, ok := configured[name]; !ok {
				log.Fatalf("parallax360: the configuration lists no %q service; delete systemconfig.json and start again to regenerate it", name)
			}
		}
	}

	var control, feedback []int
	for _, w := range cfg.Wheels {
		control, feedback = append(control, w.ControlGPIO), append(feedback, w.FeedbackGPIO)
	}
	edges, err := openEdges(feedback)
	if err != nil {
		log.Fatalf("parallax360: cannot read the feedback: %v", err)
	}
	pwm, err := openPWM(control, cfg.Servo.StopUS)
	if err != nil {
		log.Fatalf("parallax360: cannot drive the servos: %v", err)
	}

	d := newDrivetrain(cfg, sys, pwm)
	byGPIO := map[uint32]*wheelFeedback{}
	for i, w := range cfg.Wheels {
		byGPIO[uint32(w.FeedbackGPIO)] = d.fb[i]
	}
	go func() {
		err := edges.run(sys.Ctx, func(gpio uint32, rising bool, ns uint64, seq uint32, arrived time.Time) {
			if fb := byGPIO[gpio]; fb != nil {
				fb.edge(rising, ns, seq, arrived)
			}
		})
		if err != nil {
			log.Printf("parallax360: reading the feedback stopped: %v; the robot will stop when it next moves", err)
		}
	}()

	var assets []*components.UnitAsset
	add := func(t *Traits, details map[string][]string) *components.UnitAsset {
		ua := &components.UnitAsset{
			Name:        t.name,
			Mission:     configuredAsset.Mission,
			Mobility:    configuredAsset.Mobility,
			TetheredTo:  configuredAsset.TetheredTo,
			Owner:       sys,
			Details:     details,
			ServicesMap: servicesFor(t.kind, configuredAsset.Services),
			Traits:      t,
		}
		ua.ServingFunc = func(w http.ResponseWriter, r *http.Request, servicePath string) {
			serving(t, w, r, servicePath)
		}
		assets = append(assets, ua)
		return ua
	}
	for i, w := range cfg.Wheels {
		details := copyDetails(configuredAsset.Details)
		details["NodeID"] = []string{strconv.Itoa(w.NodeID)}
		details["Side"] = []string{w.Side}
		d.assets[i] = add(&Traits{name: w.Name, kind: "wheel", wheel: i, dt: d}, details)
	}
	add(&Traits{name: "Vehicle", kind: "vehicle", wheel: -1, dt: d}, copyDetails(configuredAsset.Details))

	log.Printf("parallax360: %s on GPIO %d/%d and %s on GPIO %d/%d (control/feedback); the robot is stopped until %s takes control",
		cfg.Wheels[0].Name, cfg.Wheels[0].ControlGPIO, cfg.Wheels[0].FeedbackGPIO,
		cfg.Wheels[1].Name, cfg.Wheels[1].ControlGPIO, cfg.Wheels[1].FeedbackGPIO, d.helm.priorityNames())
	go d.run(sys.Ctx)

	return assets, func() {
		d.stopAll()
		pwm.close()
		log.Println("parallax360: servos stopped and PWM released")
	}
}

func copyDetails(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}
