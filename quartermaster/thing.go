/*******************************************************************************
 * Copyright (c) 2026 Synecdoque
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
 ***************************************************************************SDG*/

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/forms"
	"github.com/sdoque/mbaigo/usecases"
)

//-------------------------------------The form it reports in

// Installation_v1 is what a quartermaster reports about its host: the release
// it installed, how its last attempt went, and what each system it looks after
// is running.
//
// Defined here rather than in mbaigo's forms because nothing consumes it yet;
// it moves there when something does.
type Installation_v1 struct {
	// Release is the last release installed completely on this host.
	Release string `json:"release"`
	// State is current, installing, restarting, failed, refused, unreachable,
	// unconfigured or unchecked.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Latest is the release of the last manifest read, which differs from
	// Release while installing and after a failure.
	Latest    string            `json:"latest,omitempty"`
	CheckedAt time.Time         `json:"checkedAt,omitzero"`
	Systems   []InstalledBinary `json:"systems"`
	Timestamp time.Time         `json:"timestamp"`
	Version   string            `json:"version"`
}

// InstalledBinary is one system this host runs and the binary it has on disk.
type InstalledBinary struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	// Current says whether it is the binary the last manifest read names.
	Current bool `json:"current"`
}

func (f *Installation_v1) NewForm() forms.Form {
	f.Version = "Installation_v1"
	return f
}

func (f *Installation_v1) FormVersion() string { return f.Version }

func init() {
	forms.FormTypeMap["Installation_v1"] = reflect.TypeOf(Installation_v1{})
}

//-------------------------------------Define the unit asset

// Traits configures the quartermaster and holds its state.
type Traits struct {
	// ManifestURL is the signed manifest this host follows; its signature is
	// at the same URL with .sig appended. One per cloud, so that a release
	// reaches the lab before the cottage. Empty: install nothing.
	ManifestURL string `json:"manifestURL"`
	// PublicKey is the Ed25519 key manifests must be signed with, as
	// "quartermaster -keygen" prints it. Not the cloud's CA: the CA is online,
	// and a key that approves installs belongs offline.
	PublicKey string `json:"publicKey"`
	// SystemsDir holds one folder per system. Relative to the working
	// directory, which systemd sets to this system's own folder.
	SystemsDir string `json:"systemsDir"`
	// Suffix is this platform's binary suffix in that folder.
	Suffix string `json:"suffix"`
	// CheckMinutes is how often the manifest is read. Each host varies it by
	// a tenth so that a cloud's hosts do not all restart together.
	CheckMinutes int `json:"checkMinutes"`
	// VerifySeconds is how long a restarted system has to be certified and
	// serving before it is rolled back.
	VerifySeconds int `json:"verifySeconds"`
	// SettleSeconds is how long it must then stay up.
	SettleSeconds int `json:"settleSeconds"`

	key       ed25519.PublicKey
	installer *installer
	report    atomic.Pointer[Installation_v1]
}

const statePath = "quartermaster.state.json"

// startDelay is how long after starting the first check waits. A host that has
// just booted is starting every system at once, and a release installed into
// that would be judged by systems that are still enrolling.
const startDelay = 2 * time.Minute

//-------------------------------------Instantiate a unit asset template

func initTemplate() *components.UnitAsset {
	installation := components.Service{
		Definition: "installation",
		SubPath:    "installation",
		// Measurement, not core: which version runs where is reconnaissance,
		// so it is served behind the authorizer, as the maitreD's load is.
		Mission:     components.MissionMeasurement,
		Details:     map[string][]string{"Forms": {"Installation_v1"}, "Methods": components.HTTPMethods("GET")},
		RegPeriod:   60,
		Description: "reports (GET) the release installed on this host, the last attempt, and each system's binary",
	}
	return &components.UnitAsset{
		Name:     "quartermaster",
		Mission:  components.MissionState,
		Mobility: components.MobilityFixed,
		ServicesMap: map[string]*components.Service{
			installation.SubPath: &installation,
		},
		Traits: &Traits{
			ManifestURL:   "",
			PublicKey:     "",
			SystemsDir:    "..",
			Suffix:        "_rpi64",
			CheckMinutes:  60,
			VerifySeconds: 180,
			SettleSeconds: 10,
		},
	}
}

//-------------------------------------Instantiate unit asset(s) based on configuration

func newResource(configuredAsset usecases.ConfigurableAsset, sys *components.System) (*components.UnitAsset, func()) {
	t := &Traits{}
	if len(configuredAsset.Traits) > 0 {
		if err := json.Unmarshal(configuredAsset.Traits[0], t); err != nil {
			log.Fatalf("the quartermaster's traits: %v", err)
		}
	}
	t.applyDefaults()

	// It installs through systemd and checks through /proc; elsewhere it
	// would report a host it cannot change.
	if runtime.GOOS != "linux" {
		log.Fatalf("the quartermaster installs through systemd and runs on Linux only, not %s", runtime.GOOS)
	}
	if t.PublicKey != "" {
		key, err := parsePublicKey(t.PublicKey)
		if err != nil {
			log.Fatalf("the quartermaster's publicKey: %v", err)
		}
		t.key = key
	}
	dir, err := filepath.Abs(t.SystemsDir)
	if err != nil {
		log.Fatalf("the quartermaster's systemsDir: %v", err)
	}
	t.installer = &installer{
		dir:    dir,
		suffix: t.Suffix,
		self:   sys.Name,
		// Its own client, not http.DefaultClient: mbaigo gives that one the
		// cloud's CA as its only root once the system is certified, and the
		// release server's certificate is signed by a public authority.
		client: &http.Client{
			Timeout:   10 * time.Minute,
			Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 15 * time.Second},
		},
		sup:     systemdUser{},
		exeHash: procExeHash,
		listening: func(ctx context.Context, name string) error {
			addr, err := servingAddress(dir, name)
			if err != nil {
				return err
			}
			return waitServing(ctx, addr)
		},
		verifyFor: time.Duration(t.VerifySeconds) * time.Second,
		settleFor: time.Duration(t.SettleSeconds) * time.Second,
		statePath: statePath,
	}
	if err := t.installer.load(); err != nil {
		log.Fatalf("the quartermaster's state, %s: %v", statePath, err)
	}

	ua := &components.UnitAsset{
		Name:        configuredAsset.Name,
		Mission:     configuredAsset.Mission,
		Mobility:    configuredAsset.Mobility,
		TetheredTo:  configuredAsset.TetheredTo,
		Owner:       sys,
		Details:     configuredAsset.Details,
		ServicesMap: usecases.MakeServiceMap(configuredAsset.Services),
		Traits:      t,
	}
	ua.ServingFunc = func(w http.ResponseWriter, r *http.Request, servicePath string) {
		serving(t, w, r, servicePath)
	}
	go t.run(sys.Ctx)

	return ua, func() {}
}

func (t *Traits) applyDefaults() {
	if t.SystemsDir == "" {
		t.SystemsDir = ".."
	}
	if t.Suffix == "" {
		t.Suffix = "_rpi64"
	}
	if t.CheckMinutes <= 0 {
		t.CheckMinutes = 60
	}
	if t.VerifySeconds <= 0 {
		t.VerifySeconds = 180
	}
	if t.SettleSeconds <= 0 {
		t.SettleSeconds = 10
	}
}

//-------------------------------------The update loop

// run finishes a self update if one is pending, then checks the manifest on a
// timer for as long as the system runs.
func (t *Traits) run(ctx context.Context) {
	in := t.installer
	t.publish("unchecked", "", nil)
	if in.st.Self != nil {
		own, err := ownHash()
		if err != nil {
			log.Printf("cannot hash this quartermaster's own binary: %v", err)
		}
		err = in.finishSelfUpdate(ctx, own)
		if errors.Is(err, errSelfRolledBack) {
			// Exit with a failure so that systemd starts the restored binary.
			log.Printf("%v; exiting so that it is started", err)
			os.Exit(1)
		}
		if err != nil {
			log.Printf("self update: %v", err)
		}
	}

	timer := time.NewTimer(startDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		t.check(ctx)
		timer.Reset(jittered(time.Duration(t.CheckMinutes) * time.Minute))
	}
}

// check reads the manifest once and installs it if it is new.
func (t *Traits) check(ctx context.Context) {
	if t.ManifestURL == "" || t.key == nil {
		t.publish("unconfigured", "manifestURL and publicKey are both needed to install anything", nil)
		return
	}
	in := t.installer
	m, base, err := in.fetch(ctx, t.ManifestURL, t.key)
	if err != nil {
		state := "unreachable"
		if errors.Is(err, errRefused) {
			state = "refused"
		}
		log.Printf("manifest %s: %v", t.ManifestURL, err)
		t.publish(state, err.Error(), nil)
		return
	}
	t.publish("installing", "", m)
	err = in.apply(ctx, m, base)
	var failure *installFailure
	switch {
	case err == nil:
		t.publish("current", "", m)
	case errors.Is(err, errRestartingSelf):
		t.publish("restarting", err.Error(), m)
	case errors.As(err, &failure):
		log.Printf("release %s was not installed: %v", m.Release, err)
		t.publish("failed", err.Error(), m)
	case errors.Is(err, errRefused):
		log.Printf("release %s: %v", m.Release, err)
		t.publish("refused", err.Error(), m)
	default:
		log.Printf("release %s: %v; trying again at the next check", m.Release, err)
		t.publish("unreachable", err.Error(), m)
	}
}

// publish replaces the report.
func (t *Traits) publish(state, reason string, m *Manifest) {
	in := t.installer
	r := &Installation_v1{
		Release:   in.st.Release,
		State:     state,
		Reason:    reason,
		Timestamp: time.Now(),
	}
	r.NewForm()
	if prev := t.report.Load(); prev != nil {
		r.Latest, r.CheckedAt, r.Systems = prev.Latest, prev.CheckedAt, prev.Systems
	}
	if m != nil {
		r.Latest = m.Release
		r.CheckedAt = time.Now()
		r.Systems = in.inventory(m)
	}
	t.report.Store(r)
}

// inventory lists the systems this host runs from a manifest, with what each
// has on disk.
func (in *installer) inventory(m *Manifest) []InstalledBinary {
	list := []InstalledBinary{}
	for _, e := range m.Systems {
		if !in.sup.enabled(e.Name) {
			continue
		}
		sum, _, err := hashFile(in.binPath(e.Name))
		if err != nil {
			continue
		}
		list = append(list, InstalledBinary{Name: e.Name, SHA256: sum, Current: sum == e.SHA256})
	}
	return list
}

// jittered varies a period by up to a tenth either way.
func jittered(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()-0.5)*0.2*float64(d))
}

// ownHash hashes this process's own executable as it runs.
func ownHash() (string, error) {
	sum, _, err := hashFile("/proc/self/exe")
	return sum, err
}

//-------------------------------------Unit asset's function methods

func (t *Traits) installation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method is not supported.", http.StatusMethodNotAllowed)
		return
	}
	usecases.HTTPProcessGetRequest(w, r, t.report.Load())
}
