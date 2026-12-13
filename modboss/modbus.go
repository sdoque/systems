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

// The connection to the PLC, shared by every register and used by one
// exchange at a time.

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Modbus function codes.
const (
	fcReadCoils          byte = 1
	fcReadDiscreteInputs byte = 2
	fcReadHoldingRegs    byte = 3
	fcReadInputRegs      byte = 4
	fcWriteCoil          byte = 5
	fcWriteRegister      byte = 6
)

// Most a single request may read, from the Modbus application protocol.
const (
	maxReadBits      = 2000
	maxReadRegisters = 125
)

var modbusExceptions = map[byte]string{
	0x01: "Illegal Function",
	0x02: "Illegal Data Address",
	0x03: "Illegal Data Value",
	0x04: "Slave Device Failure",
}

// errException is a refusal by the PLC: it answered, so the connection is fine.
var errException = errors.New("modbus exception")

// plc is a Modbus TCP connection to one server.
//
// One exchange at a time. Every register used to share a bare connection and
// write a request, then read "the" response, all with transaction ID 1, so two
// HTTP requests arriving together could each read the other's answer. With a
// poller beside the handlers that would have been routine rather than rare.
//
// The connection is opened when first needed and dropped on any fault, so the
// next exchange reconnects. A PLC that restarts, or a cable pulled and put
// back, is then a gap in the readings rather than a system that has to be
// restarted by hand.
type plc struct {
	address string
	unitID  byte
	timeout time.Duration
	dial    func(network, address string, timeout time.Duration) (net.Conn, error)

	mu   sync.Mutex
	conn net.Conn
	txID uint16
}

func newPLC(address string) *plc {
	return &plc{address: address, unitID: 1, timeout: 2 * time.Second, dial: net.DialTimeout}
}

// exchange sends one request PDU and returns the response PDU, function code
// first.
func (p *plc) exchange(pdu []byte) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.conn == nil {
		conn, err := p.dial("tcp", p.address, p.timeout)
		if err != nil {
			return nil, fmt.Errorf("connecting to the PLC at %s: %w", p.address, err)
		}
		p.conn = conn
	}
	resp, err := p.roundTrip(pdu)
	if err != nil && !errors.Is(err, errException) {
		// Anything but a refusal leaves the stream in an unknown place: a
		// response half read, or one still on its way. Start clean next time.
		p.conn.Close()
		p.conn = nil
	}
	return resp, err
}

func (p *plc) roundTrip(pdu []byte) ([]byte, error) {
	p.txID++
	frame := make([]byte, 7+len(pdu))
	binary.BigEndian.PutUint16(frame[0:2], p.txID)
	binary.BigEndian.PutUint16(frame[2:4], 0) // protocol: Modbus
	binary.BigEndian.PutUint16(frame[4:6], uint16(1+len(pdu)))
	frame[6] = p.unitID
	copy(frame[7:], pdu)

	if err := p.conn.SetDeadline(time.Now().Add(p.timeout)); err != nil {
		return nil, err
	}
	if _, err := p.conn.Write(frame); err != nil {
		return nil, fmt.Errorf("sending to the PLC: %w", err)
	}
	header := make([]byte, 7)
	if _, err := io.ReadFull(p.conn, header); err != nil {
		return nil, fmt.Errorf("reading the PLC's answer: %w", err)
	}
	length := int(binary.BigEndian.Uint16(header[4:6]))
	if length < 2 || length > 254 {
		return nil, fmt.Errorf("the PLC's answer declares a length of %d", length)
	}
	resp := make([]byte, length-1)
	if _, err := io.ReadFull(p.conn, resp); err != nil {
		return nil, fmt.Errorf("reading the PLC's answer: %w", err)
	}
	if got := binary.BigEndian.Uint16(header[0:2]); got != p.txID {
		return nil, fmt.Errorf("the PLC answered transaction %d, expected %d", got, p.txID)
	}
	if binary.BigEndian.Uint16(header[2:4]) != 0 {
		return nil, errors.New("the PLC's answer is not Modbus")
	}
	if resp[0] == pdu[0]|0x80 {
		desc, ok := modbusExceptions[resp[1]]
		if !ok {
			desc = "Unknown Exception"
		}
		return nil, fmt.Errorf("%w: function 0x%X, code 0x%X (%s)", errException, pdu[0], resp[1], desc)
	}
	if resp[0] != pdu[0] {
		return nil, fmt.Errorf("the PLC answered function 0x%X to a request for 0x%X", resp[0], pdu[0])
	}
	return resp, nil
}

// readBits reads count coils or discrete inputs from start.
func (p *plc) readBits(fc byte, start, count uint16) ([]bool, error) {
	resp, err := p.exchange(simplePDU(fc, start, count))
	if err != nil {
		return nil, err
	}
	want := (int(count) + 7) / 8
	if len(resp) < 2 || int(resp[1]) != want || len(resp) < 2+want {
		return nil, fmt.Errorf("the PLC returned %d bytes for %d bits", len(resp)-1, count)
	}
	bits := make([]bool, count)
	for i := range bits {
		bits[i] = resp[2+i/8]&(1<<(i%8)) != 0
	}
	return bits, nil
}

// readRegisters reads count holding or input registers from start.
func (p *plc) readRegisters(fc byte, start, count uint16) ([]uint16, error) {
	resp, err := p.exchange(simplePDU(fc, start, count))
	if err != nil {
		return nil, err
	}
	want := 2 * int(count)
	if len(resp) < 2 || int(resp[1]) != want || len(resp) < 2+want {
		return nil, fmt.Errorf("the PLC returned %d bytes for %d registers", len(resp)-1, count)
	}
	regs := make([]uint16, count)
	for i := range regs {
		regs[i] = binary.BigEndian.Uint16(resp[2+2*i:])
	}
	return regs, nil
}

// writeCoil sets one coil.
func (p *plc) writeCoil(address uint16, on bool) error {
	value := uint16(0x0000)
	if on {
		value = 0xFF00
	}
	_, err := p.exchange(simplePDU(fcWriteCoil, address, value))
	return err
}

// writeRegister sets one holding register.
func (p *plc) writeRegister(address, value uint16) error {
	_, err := p.exchange(simplePDU(fcWriteRegister, address, value))
	return err
}

// readRequest is the request PDU every read, and both single writes, share:
// a function code and two 16-bit fields.
func simplePDU(fc byte, a, b uint16) []byte {
	pdu := make([]byte, 5)
	pdu[0] = fc
	binary.BigEndian.PutUint16(pdu[1:3], a)
	binary.BigEndian.PutUint16(pdu[3:5], b)
	return pdu
}

// close drops the connection.
func (p *plc) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		p.conn.Close()
		p.conn = nil
	}
}
