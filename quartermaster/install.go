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

// Installing a release on this host: fetch, check, swap, restart, verify, and
// put the previous binary back when the new one does not come up.

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// supervisor is what starts and stops the systems: systemd in deployment, a
// fake in the tests.
type supervisor interface {
	// enabled says whether this host runs the system. Only those are updated:
	// adding a system to a host needs its configuration written, which is a
	// person's job, not the quartermaster's.
	enabled(name string) bool
	// restart stops the system and starts it again, returning once started.
	restart(ctx context.Context, name string) error
	// restartLater asks for a restart and returns at once: the one way for the
	// quartermaster to restart itself.
	restartLater(name string) error
	// mainPID is the process the supervisor started for the system.
	mainPID(name string) (int, error)
}

// state is what the quartermaster remembers across restarts.
type state struct {
	// Applied is the issue time of the last manifest installed completely.
	Applied time.Time `json:"applied"`
	Release string    `json:"release"`
	// Failed is the issue time of a manifest whose installation failed and was
	// rolled back. It is not tried again: retrying would restart a system every
	// check, and a binary that did not come up will not come up next hour
	// either. A newer manifest replaces it.
	Failed        time.Time `json:"failed,omitzero"`
	FailedRelease string    `json:"failedRelease,omitempty"`
	FailedReason  string    `json:"failedReason,omitempty"`
	// Self is set between replacing its own binary and the new process
	// confirming it came up.
	Self *selfUpdate `json:"self,omitempty"`
}

type selfUpdate struct {
	Issued  time.Time `json:"issued"`
	Release string    `json:"release"`
	SHA256  string    `json:"sha256"`
}

// installer carries out releases. It is used from one goroutine only.
type installer struct {
	dir    string // the folder holding one folder per system: ~/rpiExec
	suffix string // the platform's binary suffix: _rpi64
	self   string // this system's name, which it updates last
	client *http.Client
	sup    supervisor
	// exeHash hashes the file a process is running.
	exeHash func(pid int) (string, error)
	// listening blocks until the system is serving, or ctx ends.
	listening func(ctx context.Context, name string) error
	verifyFor time.Duration // how long a restarted system has to come up
	settleFor time.Duration // how long it must then stay up
	statePath string
	st        state
}

var (
	// errRestartingSelf means the new quartermaster is in place and this
	// process is about to be stopped by the restart it asked for.
	errRestartingSelf = errors.New("the new quartermaster is in place; restarting into it")
	// errSelfRolledBack means this process is the new quartermaster, it did
	// not come up, and the previous binary is back in its place. The caller
	// exits so that systemd starts the previous one.
	errSelfRolledBack = errors.New("this quartermaster did not come up; the previous one is restored")
	// errRefused marks a manifest that was read and not believed: a bad
	// signature, a malformed list, or an older release than the one installed.
	// Not a network fault, so not something the next check will cure.
	errRefused = errors.New("manifest refused")
)

// installFailure is a release that was tried and rolled back.
type installFailure struct {
	system string
	err    error
}

func (f *installFailure) Error() string { return fmt.Sprintf("%s: %v", f.system, f.err) }
func (f *installFailure) Unwrap() error { return f.err }

// fetch reads the manifest and its signature, and returns the manifest only if
// the signature holds.
func (in *installer) fetch(ctx context.Context, manifestURL string, key ed25519.PublicKey) (*Manifest, *url.URL, error) {
	base, err := url.Parse(manifestURL)
	if err != nil {
		return nil, nil, err
	}
	body, err := in.get(ctx, manifestURL, 1<<20)
	if err != nil {
		return nil, nil, err
	}
	sig, err := in.get(ctx, manifestURL+".sig", 1<<10)
	if err != nil {
		return nil, nil, err
	}
	m, err := openManifest(body, sig, key)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errRefused, err)
	}
	return m, base, nil
}

func (in *installer) get(ctx context.Context, u string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := in.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", u, limit)
	}
	return data, nil
}

func (in *installer) binPath(name string) string {
	return filepath.Join(in.dir, name, name+in.suffix)
}

// apply installs a verified manifest. It returns nil when the host is on that
// release, an *installFailure when a system was rolled back, errRestartingSelf
// when the last step is the quartermaster restarting itself, and any other
// error for a fault worth trying again at the next check (a download).
func (in *installer) apply(ctx context.Context, m *Manifest, base *url.URL) error {
	switch {
	case m.Issued.Before(in.st.Applied):
		return fmt.Errorf("%w: it was issued %s, before the installed one (%s), and an old release is not reinstalled",
			errRefused, m.Issued.Format(time.RFC3339), in.st.Applied.Format(time.RFC3339))
	case m.Issued.Equal(in.st.Applied):
		return nil
	case m.Issued.Equal(in.st.Failed):
		return &installFailure{system: "release " + m.Release, err: errors.New(in.st.FailedReason)}
	}

	plan, err := in.plan(m)
	if err != nil {
		return err
	}
	if err := in.downloadAll(ctx, plan, base); err != nil {
		return err
	}
	for i, e := range plan {
		if e.Name == in.self {
			return in.replaceSelf(m, e) // last, by rolloutOrder
		}
		log.Printf("installing %s of release %s", e.Name, m.Release)
		if err := in.replace(ctx, e); err != nil {
			in.discard(plan[i+1:])
			if ctx.Err() != nil {
				return ctx.Err() // stopped, not failed: the next start looks again
			}
			in.st.Failed, in.st.FailedRelease, in.st.FailedReason = m.Issued, m.Release, err.Error()
			in.save()
			return &installFailure{system: e.Name, err: err}
		}
		log.Printf("%s is running release %s", e.Name, m.Release)
	}
	in.applied(m.Issued, m.Release)
	return nil
}

// plan lists the systems this host runs whose binaries differ from the
// manifest's, in the order they are to be installed.
func (in *installer) plan(m *Manifest) ([]ManifestEntry, error) {
	var plan []ManifestEntry
	for _, e := range rolloutOrder(m.Systems) {
		if !in.sup.enabled(e.Name) {
			continue
		}
		sum, _, err := hashFile(in.binPath(e.Name))
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("%s is enabled but %s is missing; it is not installed by the quartermaster", e.Name, in.binPath(e.Name))
			continue
		}
		if err != nil {
			return nil, err
		}
		if sum != e.SHA256 {
			plan = append(plan, e)
		}
	}
	return plan, nil
}

// downloadAll fetches every binary of the plan before anything is replaced, so
// a network that fails halfway leaves the host as it was rather than half
// updated.
func (in *installer) downloadAll(ctx context.Context, plan []ManifestEntry, base *url.URL) error {
	for i, e := range plan {
		ref, err := url.Parse(e.File)
		if err != nil {
			return err
		}
		if err := in.download(ctx, base.ResolveReference(ref).String(), e, in.binPath(e.Name)+".new"); err != nil {
			in.discard(plan[:i+1])
			return fmt.Errorf("downloading %s: %w", e.Name, err)
		}
	}
	return nil
}

// download writes a binary to dest, and keeps it only if its size and hash are
// the manifest's.
func (in *installer) download(ctx context.Context, u string, e ManifestEntry, dest string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := in.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dest)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, e.Size+1))
	if err != nil {
		return err
	}
	if n != e.Size {
		return fmt.Errorf("received %d bytes, the manifest says %d", n, e.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != e.SHA256 {
		return fmt.Errorf("received a binary hashing to %s, the manifest says %s", got, e.SHA256)
	}
	if err := f.Chmod(0o755); err != nil {
		return err
	}
	return f.Sync()
}

// discard removes downloaded binaries that will not be installed.
func (in *installer) discard(entries []ManifestEntry) {
	for _, e := range entries {
		os.Remove(in.binPath(e.Name) + ".new")
	}
}

// swap puts the downloaded binary in place and keeps the current one as
// .previous. A running process is unaffected: it keeps the file it started
// from, under its new name.
func (in *installer) swap(name string) error {
	p := in.binPath(name)
	if err := os.Rename(p, p+".previous"); err != nil {
		return err
	}
	if err := os.Rename(p+".new", p); err != nil {
		if rerr := os.Rename(p+".previous", p); rerr != nil {
			return fmt.Errorf("%v, and putting the previous binary back failed too: %v", err, rerr)
		}
		return err
	}
	return nil
}

// restore puts the previous binary back.
func (in *installer) restore(name string) error {
	p := in.binPath(name)
	return os.Rename(p+".previous", p)
}

// replace installs one system and verifies it, and rolls it back if it does
// not come up.
func (in *installer) replace(ctx context.Context, e ManifestEntry) error {
	if err := in.swap(e.Name); err != nil {
		return err
	}
	verr := in.restartAndVerify(ctx, e.Name, e.SHA256)
	if verr == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := in.restore(e.Name); err != nil {
		return fmt.Errorf("%v; the previous binary could not be put back: %v", verr, err)
	}
	if err := in.sup.restart(ctx, e.Name); err != nil {
		return fmt.Errorf("%v; the previous binary is back but did not restart: %v", verr, err)
	}
	return fmt.Errorf("%v; the previous binary is back and restarted", verr)
}

// restartAndVerify restarts a system and checks that it comes up running the
// binary it was given, and stays up.
//
// Coming up means serving: on HTTPS in a cloud with a CA, which a system binds
// only once the CA has certified it, so a binary the CA refuses fails here; on
// HTTP in a cloud without one. Running the binary means the process's own
// executable hashes to the manifest's, which tells a restarted system from one
// that never stopped.
func (in *installer) restartAndVerify(ctx context.Context, name, want string) error {
	if err := in.sup.restart(ctx, name); err != nil {
		return err
	}
	vctx, cancel := context.WithTimeout(ctx, in.verifyFor)
	defer cancel()
	if err := in.listening(vctx, name); err != nil {
		return fmt.Errorf("not serving within %s: %w", in.verifyFor, err)
	}
	pid, err := in.sup.mainPID(name)
	if err != nil {
		return err
	}
	got, err := in.exeHash(pid)
	if err != nil {
		return fmt.Errorf("cannot hash what process %d runs: %w", pid, err)
	}
	if got != want {
		return fmt.Errorf("process %d runs a binary hashing to %s, not the new one", pid, got)
	}
	select {
	case <-time.After(in.settleFor):
	case <-ctx.Done():
		return ctx.Err()
	}
	again, err := in.sup.mainPID(name)
	if err != nil {
		return fmt.Errorf("stopped within %s of coming up: %w", in.settleFor, err)
	}
	if again != pid {
		return fmt.Errorf("restarted within %s of coming up: it is crashing", in.settleFor)
	}
	return nil
}

// replaceSelf puts the new quartermaster in place and asks systemd to restart
// into it. The new process finishes the job in finishSelfUpdate.
func (in *installer) replaceSelf(m *Manifest, e ManifestEntry) error {
	log.Printf("installing %s of release %s, which restarts this system", e.Name, m.Release)
	if err := in.swap(e.Name); err != nil {
		return &installFailure{system: e.Name, err: err}
	}
	in.st.Self = &selfUpdate{Issued: m.Issued, Release: m.Release, SHA256: e.SHA256}
	in.save()
	if err := in.sup.restartLater(in.self); err != nil {
		in.st.Self = nil
		if rerr := in.restore(e.Name); rerr != nil {
			err = fmt.Errorf("%v; and the previous binary could not be put back: %v", err, rerr)
		}
		in.st.Failed, in.st.FailedRelease, in.st.FailedReason = m.Issued, m.Release, err.Error()
		in.save()
		return &installFailure{system: e.Name, err: err}
	}
	return errRestartingSelf
}

// finishSelfUpdate runs at startup. If this process was started by a self
// update, it decides whether the update held.
//
// ownHash is the hash of this process's own executable. If it is not the new
// one, the new one failed and the previous one was restored, by this function
// in the new process or by systemd's rollback unit when the new one would not
// start at all; either way, this process records the failure. If it is the new
// one, it must come up within the verification time, or it restores the
// previous binary and returns errSelfRolledBack for the caller to exit on.
func (in *installer) finishSelfUpdate(ctx context.Context, ownHash string) error {
	s := in.st.Self
	if s == nil {
		return nil
	}
	if ownHash != s.SHA256 {
		in.st.Self = nil
		in.st.Failed, in.st.FailedRelease = s.Issued, s.Release
		in.st.FailedReason = "the new quartermaster did not come up, and the previous one was restored"
		in.save()
		return &installFailure{system: in.self, err: errors.New(in.st.FailedReason)}
	}
	vctx, cancel := context.WithTimeout(ctx, in.verifyFor)
	defer cancel()
	if err := in.listening(vctx, in.self); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rerr := in.restore(in.self); rerr != nil {
			return fmt.Errorf("not serving (%v), and the previous binary could not be put back: %v", err, rerr)
		}
		return errSelfRolledBack
	}
	os.Remove(in.binPath(in.self) + ".previous")
	in.applied(s.Issued, s.Release)
	log.Printf("this quartermaster is release %s", s.Release)
	return nil
}

// applied records a release as installed.
func (in *installer) applied(issued time.Time, release string) {
	in.st.Applied, in.st.Release = issued, release
	in.st.Failed, in.st.FailedRelease, in.st.FailedReason = time.Time{}, "", ""
	in.st.Self = nil
	in.save()
}

// load reads the state; a missing file is a host that has installed nothing.
func (in *installer) load() error {
	data, err := os.ReadFile(in.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &in.st)
}

// save writes the state through a temporary file, so a power cut leaves the
// old state or the new one and never half of either.
func (in *installer) save() {
	data, err := json.MarshalIndent(in.st, "", "  ")
	if err != nil {
		log.Printf("cannot encode the quartermaster's state: %v", err)
		return
	}
	tmp := in.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("cannot write the quartermaster's state: %v", err)
		return
	}
	if err := os.Rename(tmp, in.statePath); err != nil {
		log.Printf("cannot write the quartermaster's state: %v", err)
	}
}
