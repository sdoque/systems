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

// The host: the systemd user manager that runs the systems, the processes it
// runs, and the ports they serve on.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// systemdUser runs the systems as instances of the user unit mbaigo@.service,
// one per system, in the user manager of the user that runs them all.
//
// The user's own manager rather than the system's, so that restarting a system
// needs no privilege the user does not already have: the quartermaster can do
// nothing to a host that the user it runs as could not already do by hand.
type systemdUser struct{}

func unitName(name string) string { return "mbaigo@" + name + ".service" }

func (systemdUser) systemctl(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("systemctl --user %s: %v: %s", strings.Join(args, " "), err, text)
	}
	return text, nil
}

func (s systemdUser) enabled(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := s.systemctl(ctx, "is-enabled", unitName(name))
	return err == nil && out == "enabled"
}

func (s systemdUser) restart(ctx context.Context, name string) error {
	// A system takes about two seconds to stop; systemd waits for it, so this
	// returns once the new process has been started.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	_, err := s.systemctl(ctx, "restart", unitName(name))
	return err
}

func (s systemdUser) restartLater(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.systemctl(ctx, "--no-block", "restart", unitName(name))
	return err
}

func (s systemdUser) mainPID(name string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := s.systemctl(ctx, "show", "--property=MainPID", "--value", unitName(name))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("systemd gave %q as the main process of %s", out, unitName(name))
	}
	if pid == 0 {
		return 0, fmt.Errorf("%s is not running", unitName(name))
	}
	return pid, nil
}

// procExeHash hashes the file a Linux process runs, through /proc as the
// maitreD does: the running image, not whatever is at its path now.
func procExeHash(pid int) (string, error) {
	sum, _, err := hashFile(fmt.Sprintf("/proc/%d/exe", pid))
	return sum, err
}

// servingAddress is where a system on this host answers once it is up, read
// from its own systemconfig.json.
//
// In a cloud with a CA it is the HTTPS port, which a system binds only once it
// holds a certificate, so a system that answers there has been attested by the
// maitreD and certified by the CA. Without a CA it is the HTTP port, which says
// less: the process started and is serving. The CA itself does not enroll, so
// its HTTP port is what it is checked on.
func servingAddress(dir, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name, "systemconfig.json"))
	if err != nil {
		return "", err
	}
	var conf struct {
		Protocols map[string]int `json:"protocolsNports"`
		Core      []struct {
			Name string `json:"coreSystem"`
			URL  string `json:"url"`
		} `json:"coreSystems"`
	}
	if err := json.Unmarshal(data, &conf); err != nil {
		return "", fmt.Errorf("%s's systemconfig.json: %w", name, err)
	}
	certified := false
	for _, c := range conf.Core {
		if c.Name == "ca" && c.URL != "" {
			certified = true
		}
	}
	httpPort, httpsPort := conf.Protocols["http"], conf.Protocols["https"]
	var port int
	switch {
	case certified && httpsPort > 0 && name != "ca":
		port = httpsPort
	case httpPort > 0:
		port = httpPort
	case httpsPort > 0:
		port = httpsPort
	default:
		return "", fmt.Errorf("%s's systemconfig.json gives it no port", name)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

// waitServing returns once something accepts a connection at addr.
func waitServing(ctx context.Context, addr string) error {
	var d net.Dialer
	for {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err := d.DialContext(dctx, "tcp", addr)
		cancel()
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("nothing accepted a connection at %s: %w", addr, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}
