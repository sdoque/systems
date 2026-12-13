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

// Polling the PLC on one clock, so that consumers can follow its registers
// instead of each polling modboss.

package main

import (
	"context"
	"errors"
	"log"
	"sort"
	"time"

	"github.com/sdoque/mbaigo/forms"
)

// span is a run of registers of one kind read in a single request.
type span struct {
	kind  ioType
	start uint16
	count uint16
	regs  []*Traits
}

// poller reads every readable register once per period and publishes each
// value. Modbus TCP has no push, so something has to poll; this keeps it to one
// poller on the LAN to the PLC, and the publisher then tells subscribers only
// when a value changes.
type poller struct {
	plc     *plc
	period  time.Duration
	spans   []span
	publish func(*Traits, forms.Form)
	failing bool
}

func newPoller(conn *plc, period time.Duration, registers []*Traits, publish func(*Traits, forms.Form)) *poller {
	return &poller{plc: conn, period: period, spans: plan(registers), publish: publish}
}

// plan groups registers into spans: one per kind where they lie close enough
// together to be read in one request, so a cycle costs a PLC one exchange per
// kind rather than one per register.
func plan(registers []*Traits) []span {
	byKind := map[ioType][]*Traits{}
	for _, r := range registers {
		byKind[r.IOtype] = append(byKind[r.IOtype], r)
	}
	var spans []span
	for kind := Coil; kind < numberOfIOtype; kind++ {
		regs := byKind[kind]
		sort.Slice(regs, func(i, j int) bool { return regs[i].address < regs[j].address })
		limit := uint16(maxReadRegisters)
		if kind == Coil || kind == DiscreteInput {
			limit = maxReadBits
		}
		for _, r := range regs {
			if n := len(spans); n > 0 && spans[n-1].kind == kind && int(r.address)-int(spans[n-1].start) < int(limit) {
				s := &spans[n-1]
				s.count = r.address - s.start + 1
				s.regs = append(s.regs, r)
				continue
			}
			spans = append(spans, span{kind: kind, start: r.address, count: 1, regs: []*Traits{r}})
		}
	}
	return spans
}

// run polls until ctx ends.
func (p *poller) run(ctx context.Context) {
	if len(p.spans) == 0 {
		return
	}
	tick := time.NewTicker(p.period)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		p.report(p.cycle(time.Now()))
	}
}

// report logs the start and the end of an outage, not every failed cycle:
// twenty lines a second saying the PLC is still off help nobody.
func (p *poller) report(err error) {
	switch {
	case err != nil && !p.failing:
		p.failing = true
		log.Printf("the PLC cannot be read, and its registers are not published until it can: %v", err)
	case err == nil && p.failing:
		p.failing = false
		log.Printf("the PLC answers again; publishing its registers")
	}
}

// cycle reads every span once and publishes what it read. It returns the
// first fault, having still read what it could.
func (p *poller) cycle(now time.Time) error {
	var first error
	for _, s := range p.spans {
		err := p.readSpan(s, now)
		if errors.Is(err, errException) && len(s.regs) > 1 {
			// The PLC refused the whole span: probably an address in a gap
			// between two configured registers that it does not map. Read them
			// one at a time instead; it costs more exchanges, and works.
			err = nil
			for _, r := range s.regs {
				if e := p.readSpan(span{kind: s.kind, start: r.address, count: 1, regs: []*Traits{r}}, now); e != nil && err == nil {
					err = e
				}
			}
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (p *poller) readSpan(s span, now time.Time) error {
	switch s.kind {
	case Coil, DiscreteInput:
		bits, err := p.plc.readBits(functionFor(s.kind), s.start, s.count)
		if err != nil {
			return err
		}
		for _, r := range s.regs {
			p.publish(r, binaryForm(bits[r.address-s.start], now))
		}
	default:
		regs, err := p.plc.readRegisters(functionFor(s.kind), s.start, s.count)
		if err != nil {
			return err
		}
		for _, r := range s.regs {
			p.publish(r, analogForm(regs[r.address-s.start], now))
		}
	}
	return nil
}
