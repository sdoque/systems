//go:build linux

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

// The feedback wires are read through the kernel's GPIO character device
// (<linux/gpio.h>, the v2 interface), with the standard library's syscall
// package and nothing else. The kernel timestamps each edge in its interrupt
// handler, so the time between two edges is the signal's, give or take the
// interrupt's latency, and not when this program got round to reading it.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	flagInput       = 1 << 2 // GPIO_V2_LINE_FLAG_INPUT
	flagEdgeRising  = 1 << 4 // GPIO_V2_LINE_FLAG_EDGE_RISING
	flagEdgeFalling = 1 << 5 // GPIO_V2_LINE_FLAG_EDGE_FALLING
	eventRising     = 1      // GPIO_V2_LINE_EVENT_RISING_EDGE

	// The Pi 5's header pins are on the RP1 I/O controller, and this is its
	// GPIO chip's label. Which /dev/gpiochipN that is has changed between
	// kernels, so it is found by label.
	rp1Label = "pinctrl-rp1"
)

type gpiochipInfo struct {
	name, label [32]byte
	lines       uint32
}

type lineAttribute struct {
	id, padding uint32
	value       uint64 // a union of flags, values and a debounce period
}

type lineConfigAttribute struct {
	attr lineAttribute
	mask uint64
}

type lineConfig struct {
	flags    uint64
	numAttrs uint32
	padding  [5]uint32
	attrs    [10]lineConfigAttribute
}

type lineRequest struct {
	offsets         [64]uint32
	consumer        [32]byte
	config          lineConfig
	numLines        uint32
	eventBufferSize uint32
	padding         [5]uint32
	fd              int32
}

// lineEvent is struct gpio_v2_line_event, 48 bytes.
const lineEventSize = 48

// The kernel reads these by layout, so a size that differs from C's is a
// request that configures garbage. These fail to compile instead: an array
// length that would be negative is an error. Every 64-bit field falls on a
// multiple of eight, so the layout is C's on 32-bit ARM too.
var (
	_ [unsafe.Sizeof(gpiochipInfo{}) - 68]byte
	_ [68 - unsafe.Sizeof(gpiochipInfo{})]byte
	_ [unsafe.Sizeof(lineRequest{}) - 592]byte
	_ [592 - unsafe.Sizeof(lineRequest{})]byte
)

// _IOR(0xB4, 0x01, struct gpiochip_info) and _IOWR(0xB4, 0x07, struct
// gpio_v2_line_request).
const (
	iocGetChipInfo = 2<<30 | uintptr(unsafe.Sizeof(gpiochipInfo{}))<<16 | 0xB4<<8 | 0x01
	iocGetLine     = 3<<30 | uintptr(unsafe.Sizeof(lineRequest{}))<<16 | 0xB4<<8 | 0x07
)

// edgeReader is one request for both feedback lines.
type edgeReader struct {
	f *os.File
}

// openEdges asks for both edges on each of the given GPIOs of the RP1.
func openEdges(gpios []int) (*edgeReader, error) {
	chip, err := findChip(rp1Label)
	if err != nil {
		return nil, err
	}
	defer chip.Close()

	var req lineRequest
	for i, g := range gpios {
		req.offsets[i] = uint32(g)
	}
	req.numLines = uint32(len(gpios))
	copy(req.consumer[:], "parallax360 feedback")
	req.config.flags = flagInput | flagEdgeRising | flagEdgeFalling
	// The most the kernel keeps: at 910 Hz two edges a cycle on two lines is
	// 3640 events a second, and this is a quarter of a second of them should
	// the reader be held up.
	req.eventBufferSize = 1024
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, chip.Fd(), iocGetLine, uintptr(unsafe.Pointer(&req))); errno != 0 {
		if errno == syscall.EBUSY {
			return nil, fmt.Errorf("GPIO %v: a line is already in use (another program, or a device-tree overlay, has it)", gpios)
		}
		return nil, fmt.Errorf("requesting GPIO %v from %s: %w", gpios, chip.Name(), errno)
	}
	// Nonblocking, so the read goes through the runtime's poller and closing
	// the file interrupts it.
	if err := syscall.SetNonblock(int(req.fd), true); err != nil {
		syscall.Close(int(req.fd))
		return nil, err
	}
	return &edgeReader{f: os.NewFile(uintptr(req.fd), "gpio-feedback")}, nil
}

// findChip opens the GPIO chip with the given label.
func findChip(label string) (*os.File, error) {
	paths, _ := filepath.Glob("/dev/gpiochip*")
	var seen []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return nil, fmt.Errorf("%s is not readable by this user: add the user to the gpio group "+
					"(sudo usermod -aG gpio $USER, then log out and back in) rather than running with sudo, "+
					"which would leave the system unattestable", p)
			}
			continue
		}
		var info gpiochipInfo
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), iocGetChipInfo, uintptr(unsafe.Pointer(&info))); errno == 0 {
			l := strings.TrimRight(string(info.label[:]), "\x00")
			if l == label {
				return f, nil
			}
			seen = append(seen, l)
		}
		f.Close()
	}
	return nil, fmt.Errorf("no GPIO chip labeled %q (found %v): parallax360 needs a Raspberry Pi 5", label, seen)
}

// run reads edges until ctx ends, handing each to onEdge.
func (e *edgeReader) run(ctx context.Context, onEdge func(gpio uint32, rising bool, ns uint64, seq uint32, arrived time.Time)) error {
	go func() {
		<-ctx.Done()
		e.f.Close()
	}()
	buf := make([]byte, 64*lineEventSize)
	for {
		n, err := e.f.Read(buf)
		arrived := time.Now()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		for i := 0; i+lineEventSize <= n; i += lineEventSize {
			ev := buf[i : i+lineEventSize]
			onEdge(binary.LittleEndian.Uint32(ev[12:16]), // offset
				binary.LittleEndian.Uint32(ev[8:12]) == eventRising, // id
				binary.LittleEndian.Uint64(ev[0:8]),                 // timestamp_ns
				binary.LittleEndian.Uint32(ev[20:24]),               // line_seqno
				arrived)
		}
	}
}
