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

// The servos' control signal: a pulse every 20 ms whose width is the speed,
// from the Raspberry Pi 5's hardware PWM. The PWM block is on the RP1 I/O
// controller and the kernel exposes it through sysfs, as in the parallax
// system, which this is taken from.

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ServoModel is how a pulse width turns into a speed: Parallax's table, with
// what varies from servo to servo and with the battery left configurable.
//
//	1280 … 1480 µs   clockwise, 140 … 0 rev/min
//	1480 … 1520 µs   stopped
//	1520 … 1720 µs   counterclockwise, 0 … 140 rev/min
//
// (#900-00360 v1.2, page 2, at 6 V; "fairly linear" in between, page 3.) The
// speed loop corrects what this gets wrong, so it need only be close.
type ServoModel struct {
	StopUS     int     `json:"stopMicroseconds"`     // the middle of the deadband
	DeadbandUS int     `json:"deadbandMicroseconds"` // from the middle to where it starts to turn
	FullUS     int     `json:"fullMicroseconds"`     // from the middle to full speed
	RPMAtFull  float64 `json:"rpmAtFull"`            // the speed at full
}

func defaultServo() ServoModel {
	return ServoModel{StopUS: 1500, DeadbandUS: 20, FullUS: 220, RPMAtFull: 140}
}

// pulse is the width that turns the shaft at ccwRPM, counterclockwise seen
// facing the horn. Zero is the middle of the deadband, where it holds still.
func (m ServoModel) pulse(ccwRPM float64) int {
	if ccwRPM == 0 {
		return m.StopUS
	}
	off := float64(m.DeadbandUS) + math.Min(math.Abs(ccwRPM)/m.RPMAtFull, 1)*float64(m.FullUS-m.DeadbandUS)
	if ccwRPM > 0 {
		return m.StopUS + int(math.Round(off))
	}
	return m.StopUS - int(math.Round(off))
}

// pulser drives the servos' control lines. A test stands in for the PWM.
type pulser interface {
	setPulse(wheel int, us int) error
	close()
}

// sysfsPWM is the RP1's PWM channels, one per wheel.
type sysfsPWM struct {
	chip     string
	channels []int
	paths    []string
}

const periodNS = 20_000_000 // 50 Hz: "the control signal must be sent every 20 ms" (page 2)

// openPWM exports and starts one channel per GPIO, each at the stop pulse.
func openPWM(gpios []int, stopUS int) (*sysfsPWM, error) {
	chip, err := findPWMChip()
	if err != nil {
		return nil, err
	}
	p := &sysfsPWM{chip: chip}
	for _, g := range gpios {
		ch, err := rp1Channel(g)
		if err != nil {
			p.close()
			return nil, err
		}
		path, err := exportPWM(chip, ch)
		if err != nil {
			p.close()
			return nil, err
		}
		p.channels, p.paths = append(p.channels, ch), append(p.paths, path)
		steps := []struct {
			file string
			v    int64
		}{
			{"enable", 0},
			{"period", periodNS},
			{"duty_cycle", int64(stopUS) * 1000},
			{"enable", 1},
		}
		for _, s := range steps {
			if err := pwmWrite(filepath.Join(path, s.file), s.v); err != nil {
				p.close()
				return nil, fmt.Errorf("GPIO %d (PWM channel %d): %s: %w", g, ch, s.file, err)
			}
		}
	}
	return p, nil
}

func (p *sysfsPWM) setPulse(wheel int, us int) error {
	return pwmWrite(filepath.Join(p.paths[wheel], "duty_cycle"), int64(us)*1000)
}

// close stops the pulses. A Feedback 360° that hears no pulse does not turn,
// and draws its idle 15 mA rather than holding against the deadband.
func (p *sysfsPWM) close() {
	for i, path := range p.paths {
		_ = pwmWrite(filepath.Join(path, "enable"), 0)
		_ = os.WriteFile(filepath.Join(p.chip, "unexport"), []byte(strconv.Itoa(p.channels[i])), 0o644)
	}
}

// rp1Channel is the RP1 PWM0 channel on a GPIO.
func rp1Channel(gpio int) (int, error) {
	switch gpio {
	case 12:
		return 0, nil
	case 13:
		return 1, nil
	case 18:
		return 2, nil
	case 19:
		return 3, nil
	}
	return 0, fmt.Errorf("GPIO %d has no hardware PWM on the Raspberry Pi 5 (use 12, 13, 18 or 19)", gpio)
}

// findPWMChip finds the RP1's PWM, the chip with four channels. Kernels from
// 6.12 call it pwmchip0, earlier ones pwmchip2.
func findPWMChip() (string, error) {
	candidates, _ := filepath.Glob("/sys/class/pwm/pwmchip*")
	for _, c := range candidates {
		b, err := os.ReadFile(filepath.Join(c, "npwm"))
		if err != nil {
			continue
		}
		if n, _ := strconv.Atoi(strings.TrimSpace(string(b))); n >= 4 {
			return c, nil
		}
	}
	return "", errors.New("no four-channel PWM chip in /sys/class/pwm: add dtoverlay=pwm-2chan to /boot/firmware/config.txt and reboot")
}

// exportPWM makes a channel's files appear and waits until they are writable.
//
// The kernel creates pwm<ch>/ at once, but udev changes the group of the files
// inside to gpio a moment later, and until it does a write is refused. That is
// invisible to someone typing and reliably trips a script that starts several
// systems back to back, which is how the parallax system found it.
func exportPWM(chip string, ch int) (string, error) {
	path := filepath.Join(chip, "pwm"+strconv.Itoa(ch))
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(filepath.Join(chip, "export"), []byte(strconv.Itoa(ch)), 0o644); err != nil {
			return "", err
		}
		for i := 0; i < 50; i++ {
			if _, err := os.Stat(path); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	enable := filepath.Join(path, "enable")
	var lastErr error
	for i := 0; i < 100; i++ {
		f, err := os.OpenFile(enable, os.O_WRONLY, 0)
		if err == nil {
			f.Close()
			return path, nil
		}
		lastErr = err
		if !os.IsPermission(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if os.IsPermission(lastErr) {
		// The group, not sudo: a system started with sudo cannot be attested
		// by a maitreD running as anyone else, and so enrolls on no cloud.
		return "", fmt.Errorf("%s is not writable by this user: add the user to the gpio group "+
			"(sudo usermod -aG gpio $USER, then log out and back in) rather than running with sudo, "+
			"which would leave the system unattestable", enable)
	}
	return path, lastErr
}

func pwmWrite(path string, v int64) error {
	return os.WriteFile(path, []byte(strconv.FormatInt(v, 10)), 0o644)
}
