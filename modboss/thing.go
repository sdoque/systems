/*******************************************************************************
 * Copyright (c) 2024 Synecdoque
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, subject to the following conditions:
 *
 * The software is licensed under the MIT License. See the LICENSE file in this repository for details.
 *
 * Contributors:
 *   Jan A. van Deventer, Luleå - initial implementation
 *   Thomas Hedeler, Hamburg - initial implementation
 ***************************************************************************SDG*/

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/forms"
	"github.com/sdoque/mbaigo/usecases"
)

//-------------------------------------Define the unit asset

// Traits are Asset-specific configurable parameters
type Traits struct {
	ServerAddress string              `json:"serverAddress"`
	RegisterMap   map[string][]string `json:"register_map"`
	// PollMs is how often every readable register is read and handed to its
	// subscribers, in milliseconds. A light beam interrupted for less than
	// this can be missed; see the README.
	PollMs int `json:"pollMs"`

	plc      *plc                  `json:"-"`
	ua       *components.UnitAsset `json:"-"`
	IOtype   ioType                `json:"-"`
	Address  string                `json:"-"`
	address  uint16                `json:"-"`
	Rights   string                `json:"-"`
	DataType string                `json:"-"`
	name     string                `json:"-"` // asset name for logging
}

// defaultPollMs is fast enough to see a part pass a light beam on a slow
// conveyor, and one exchange per register kind every cycle is nothing to a PLC.
const defaultPollMs = 50

// defaultHeartbeat is how long, in seconds, a register's stream may stay silent
// before it repeats its value, so a subscriber can tell a steady input from a
// modboss that has gone.
const defaultHeartbeat = 5

//-------------------------------------Instantiate a unit asset template

// initTemplate initializes a UnitAsset with default values.
func initTemplate() *components.UnitAsset {
	// Define the services that expose the capabilities of the unit asset(s)
	access := components.Service{
		Definition: "signal",
		SubPath:    "access",
		Details:    map[string][]string{"Protocol": {"tcp"}},
		RegPeriod:  30,
		// Every readable register can be followed: a consumer is told when a
		// light beam is broken or a status flag set, instead of asking modboss
		// every few milliseconds and being told nothing changed.
		SubscribeAble:    true,
		Heartbeat:        defaultHeartbeat,
		FastestHeartbeat: 1,
		Description:      "accesses the Modbus slave's coil, discrete input, holding and input registers to read (GET) the information, follow it as it changes (GET with Accept: text/event-stream), or write (PUT)",
	}

	return &components.UnitAsset{
		Name: "PLC with Modbus slave",
		// The fallback for a service that declares no mission of its own. Every
		// service this system builds at runtime derives one from its register's
		// access mode, so in practice this reaches the generated configuration
		// rather than a running service — but without it there is nothing to
		// fall back to, and the system refuses to start.
		Mission: components.MissionMeasurement,
		Details: map[string][]string{"PLC": {"Wago"}, "FunctionalLocation": {"A2307"}},
		ServicesMap: components.Services{
			access.SubPath: &access,
		},
		Traits: &Traits{
			ServerAddress: "192.168.1.6:502",
			PollMs:        defaultPollMs,
			// Entries are "address,name,rights,dataType" with an optional fifth
			// field naming the device's own functional location. Without it the
			// register inherits the PLC's, which is right for anything inside
			// the cabinet and wrong for anything out in the plant.
			RegisterMap: map[string][]string{
				"coil": {
					"00001,ConveyorStart,rw,Boolean,FeedStation",
					"00002,ConveyorStop,rw,Boolean,FeedStation",
					"00003,EmergencyStop,ro,Boolean",
				},
				"discreteInput": {
					"00001,MotorRunning,ro,Boolean,FeedStation",
					"00002,LimitSwitchReached,ro,Boolean,FeedStation",
					"00003,OverloadDetected,ro,Boolean",
				},
				"holdingRegister": {
					"00001,TargetSpeed,rw,16-bit INT,FeedStation",
					"00002,CurrentSpeed,ro,16-bit INT,FeedStation",
					"00003,BatchCounter,rw,16-bit INT",
				},
				"inputRegister": {
					"00002,TemperatureSensor2,ro,16-bit INT,DryingOven",
					"00003,VibrationSensor,ro,16-bit INT,DryingOven",
				},
			},
		},
	}
}

//-------------------------------------Instantiate the unit assets based on configuration

// newResource creates one unit asset per register, all sharing one connection
// to the PLC, and starts the poller that feeds their subscribers.
func newResource(configuredAsset usecases.ConfigurableAsset, sys *components.System) ([]*components.UnitAsset, func()) {
	baseT := &Traits{}
	if len(configuredAsset.Traits) > 0 {
		for _, raw := range configuredAsset.Traits {
			var t Traits
			if err := json.Unmarshal(raw, &t); err != nil {
				log.Println("Warning: could not unmarshal traits:", err)
			} else {
				baseT = &t
				break
			}
		}
	}
	if baseT.PollMs <= 0 {
		baseT.PollMs = defaultPollMs
	}

	// Not dialed here: the first exchange connects, and a PLC that is off when
	// modboss starts is waited for rather than fatal. After a power cut the Pi
	// is often up before the PLC is.
	conn := newPLC(baseT.ServerAddress)

	var assetCollection []*components.UnitAsset
	var registers []*Traits
	for kind, gio := range baseT.RegisterMap {
		ioKind := typeOfIO(kind)
		for _, str := range gio {
			parts := strings.Split(str, ",")
			if len(parts) < 4 {
				log.Fatalf("Bad configuration of %s\n", ioKind)
			}
			mission, err := missionForRights(parts[2])
			if err != nil {
				log.Fatalf("Bad configuration of %s register %q: %v\n", ioKind, parts[1], err)
			}
			address, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 16)
			if err != nil {
				log.Fatalf("Bad configuration of %s register %q: address %q: %v\n", ioKind, parts[1], parts[0], err)
			}

			t := &Traits{
				plc:      conn,
				IOtype:   ioKind,
				Address:  parts[0],
				address:  uint16(address),
				Rights:   parts[2],
				DataType: parts[3],
				name:     parts[1],
			}

			newDetails := make(map[string][]string)
			for k, v := range configuredAsset.Details {
				newDetails[k] = v
			}
			// An optional fifth field gives the register its own functional
			// location, replacing the one inherited from the PLC. The PLC is a
			// cabinet; the devices wired to it are spread across the plant, and
			// a failed photo sensor has to be locatable from its registration
			// alone. It is also what the authorizer's pairing rule matches on,
			// so a register left without one is treated as being wherever its
			// PLC is, which is the honest default.
			if location := registerLocation(parts); location != "" {
				newDetails["FunctionalLocation"] = []string{location}
			}
			if kind == "coil" || kind == "discreteInput" {
				newDetails["Forms"] = []string{"SignalB_v1a"}
			} else {
				newDetails["Forms"] = []string{"SignalA_v1a"}
			}

			ua := &components.UnitAsset{
				Name:        parts[1],
				Mission:     mission,
				Owner:       sys,
				Details:     newDetails,
				ServicesMap: usecases.MakeServiceMap(configuredAsset.Services),
				Traits:      t,
			}
			t.ua = ua
			access := ua.ServicesMap["access"]
			access.Definition = parts[1]
			// The register map already says whether this address may be written,
			// so the service says so too rather than leaving a consumer to try a
			// PUT and read the status code.
			if methods := methodsForRights(parts[2]); len(methods) > 0 {
				if access.Details == nil {
					access.Details = map[string][]string{}
				}
				access.Details["Methods"] = methods
			}
			// Followable exactly when readable, whatever an older configuration
			// file says: the register map is where the truth is.
			followable(access, readable(parts[2]))
			if readable(parts[2]) {
				registers = append(registers, t)
			}
			// Capture t for the closure
			tc := t
			ua.ServingFunc = func(w http.ResponseWriter, r *http.Request, servicePath string) {
				serving(tc, w, r, servicePath)
			}
			assetCollection = append(assetCollection, ua)
		}
	}

	p := newPoller(conn, time.Duration(baseT.PollMs)*time.Millisecond, registers, publish)
	go p.run(sys.Ctx)

	// Return the unit asset(s) and a cleanup function to close any connection
	return assetCollection, func() {
		log.Println("Closing the Modbus TCP connection")
		conn.close()
	}
}

// followable makes a register's service subscribable or not, and gives it a
// heartbeat if its configuration was written before it could be followed.
func followable(s *components.Service, on bool) {
	s.SubscribeAble = on
	if !on {
		return
	}
	if s.Heartbeat <= 0 {
		s.Heartbeat = defaultHeartbeat
	}
	if s.FastestHeartbeat <= 0 {
		s.FastestHeartbeat = 1
	}
}

// readable reports whether a register's access mode lets it be read.
func readable(rights string) bool {
	r := strings.ToLower(strings.TrimSpace(rights))
	return r == "ro" || r == "rw"
}

// publish hands a polled value to the register's subscribers.
func publish(t *Traits, f forms.Form) {
	usecases.Publish(t.ua, "access", f)
}

//-------------------------------------Service handlers

func (t *Traits) access(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		valueForm, err := t.read()
		if err != nil {
			log.Printf("reading %s: %v", t.name, err)
			http.Error(w, "the PLC could not be read: "+err.Error(), http.StatusBadGateway)
			return
		}
		usecases.HTTPProcessGetRequest(w, r, valueForm)
	case "PUT":
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			http.Error(w, "unreadable Content-Type: "+err.Error(), http.StatusBadRequest)
			return
		}

		defer r.Body.Close()
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "unreadable body", http.StatusBadRequest)
			return
		}
		newState, err := usecases.Unpack(bodyBytes, mediaType)
		if err != nil {
			http.Error(w, "unreadable form: "+err.Error(), http.StatusBadRequest)
			return
		}
		var value any
		switch ns := newState.(type) {
		case *forms.SignalA_v1a:
			value = ns.Value
		case *forms.SignalB_v1a:
			value = ns.Value
		default:
			log.Printf("Problem unpacking the new value for %s: unsupported form type %T", t.name, ns)
			http.Error(w, "Unsupported form type", http.StatusBadRequest)
			return
		}
		// A write that did not happen used to be answered 200, so a consumer
		// that switched a motor off had no way to learn it was still running.
		if err := t.write(value); err != nil {
			log.Printf("writing %s: %v", t.name, err)
			status := http.StatusBadGateway
			if errors.Is(err, errWrongValue) {
				status = http.StatusBadRequest
			}
			http.Error(w, err.Error(), status)
			return
		}
	default:
		http.Error(w, "Method is not supported.", http.StatusNotFound)
	}
}

// -------------------------------------Unit asset's function methods

type ioType int

const (
	Coil ioType = iota
	DiscreteInput
	HoldingRegister
	InputRegister
	numberOfIOtype //to be use as arithmetic counter (IOType + 1) % numberOfIOtype
)

// registerLocation returns the functional location declared for a register, or
// the empty string when the entry does not carry one.
//
// A register map entry is "address,name,rights,dataType" with an optional fifth
// field for the location: the four-field form remains valid and means the device
// is wherever its PLC is.
func registerLocation(parts []string) string {
	if len(parts) < 5 {
		return ""
	}
	return strings.TrimSpace(parts[4])
}

// missionForRights derives a register's mission from its access mode.
//
// The PLC is an interface, not a thing: what is wired to each register is the
// asset. A register that can only be read observes the process, and one that can
// be written acts on it. Modbus already states which in the register map — the
// third field of each entry — so the mission needs no separate configuration and
// cannot drift away from what the register actually permits.
//
// A register whose semantics are really configuration rather than actuation (a
// batch counter, say, rather than a motor command) is not distinguishable from
// the access mode alone. If that distinction is ever needed, the register map
// entry can carry an explicit mission as a sixth field, after the location.
func missionForRights(rights string) (components.Mission, error) {
	switch strings.ToLower(strings.TrimSpace(rights)) {
	case "ro":
		return components.MissionMeasurement, nil
	case "rw", "wo":
		return components.MissionActuation, nil
	}
	return components.Mission{}, fmt.Errorf("unknown access mode %q: expected ro, rw or wo", rights)
}

// methodsForRights derives the HTTP methods a register's service answers from
// its Modbus access mode, for the same reason missionForRights derives the
// mission: the register map is where the truth already is, so neither can drift
// from what the register actually permits.
//
// An unknown mode yields nothing rather than a guess; startup has already
// refused it in missionForRights.
func methodsForRights(rights string) []string {
	switch strings.ToLower(strings.TrimSpace(rights)) {
	case "ro":
		return components.HTTPMethods("GET")
	case "rw":
		return components.HTTPMethods("GET", "PUT")
	case "wo":
		return components.HTTPMethods("PUT")
	}
	return nil
}

func typeOfIO(nameIO string) ioType {
	var ioMap = map[string]ioType{
		"coil":            Coil,
		"discreteInput":   DiscreteInput,
		"holdingRegister": HoldingRegister,
		"inputRegister":   InputRegister,
	}
	if io, ok := ioMap[nameIO]; ok {
		return io
	}
	log.Fatalf("error with IO type name")
	return -1 // an error has occurred (which does not get executed)
}

// String returns the name of the type IO
func (iot ioType) String() string {
	dayNames := []string{"Coil", "DiscreteInput", "HoldingRegister", "InputRegister"}
	if iot < Coil || iot > InputRegister {
		return "Unknown"
	}
	return dayNames[iot]
}

// read reads the register now, for a GET.
func (t *Traits) read() (forms.Form, error) {
	now := time.Now()
	switch t.IOtype {
	case Coil, DiscreteInput:
		bits, err := t.plc.readBits(functionFor(t.IOtype), t.address, 1)
		if err != nil {
			return nil, err
		}
		return binaryForm(bits[0], now), nil
	case HoldingRegister, InputRegister:
		regs, err := t.plc.readRegisters(functionFor(t.IOtype), t.address, 1)
		if err != nil {
			return nil, err
		}
		return analogForm(regs[0], now), nil
	}
	return nil, fmt.Errorf("unknown IO type %v", t.IOtype)
}

// errWrongValue is a write whose value does not fit the register: the
// consumer's mistake, not the PLC's.
var errWrongValue = errors.New("value does not fit the register")

// write writes the value of the unit asset (coil or holding register)
func (t *Traits) write(value any) error {
	switch t.IOtype {
	case Coil:
		on, ok := value.(bool)
		if !ok {
			return fmt.Errorf("%w: a coil takes a binary signal, not %T", errWrongValue, value)
		}
		return t.plc.writeCoil(t.address, on)
	case HoldingRegister:
		v, ok := value.(float64)
		if !ok {
			return fmt.Errorf("%w: a register takes an analog signal, not %T", errWrongValue, value)
		}
		if v < 0 || v > 65535 || v != float64(uint16(v)) {
			return fmt.Errorf("%w: a 16-bit register holds a whole number from 0 to 65535, not %v", errWrongValue, v)
		}
		return t.plc.writeRegister(t.address, uint16(v))
	}
	return fmt.Errorf("%w: %v cannot be written", errWrongValue, t.IOtype)
}

// functionFor is the read function code for a kind of register.
func functionFor(kind ioType) byte {
	switch kind {
	case Coil:
		return fcReadCoils
	case DiscreteInput:
		return fcReadDiscreteInputs
	case HoldingRegister:
		return fcReadHoldingRegs
	default:
		return fcReadInputRegs
	}
}

func binaryForm(on bool, at time.Time) forms.Form {
	var f forms.SignalB_v1a
	f.NewForm()
	f.Value = on
	f.Timestamp = at
	return &f
}

func analogForm(v uint16, at time.Time) forms.Form {
	var f forms.SignalA_v1a
	f.NewForm()
	f.Value = float64(v)
	f.Unit = "undefined"
	f.Timestamp = at
	return &f
}
