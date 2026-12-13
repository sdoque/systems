package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/forms"
)

// fakePLC is a Modbus TCP server over a memory map. An address not in the map
// is refused with Illegal Data Address, as a PLC refuses one it does not map.
type fakePLC struct {
	t        *testing.T
	ln       net.Listener
	mu       sync.Mutex
	bits     map[byte]map[uint16]bool   // by read function: coils, discrete inputs
	regs     map[byte]map[uint16]uint16 // holding, input
	accepted atomic.Int32
	dropNext atomic.Bool // close the connection instead of answering
}

func newFakePLC(t *testing.T) *fakePLC {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakePLC{t: t, ln: ln,
		bits: map[byte]map[uint16]bool{fcReadCoils: {}, fcReadDiscreteInputs: {}},
		regs: map[byte]map[uint16]uint16{fcReadHoldingRegs: {}, fcReadInputRegs: {}}}
	t.Cleanup(func() { ln.Close() })
	go f.serve()
	return f
}

func (f *fakePLC) addr() string { return f.ln.Addr().String() }

func (f *fakePLC) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.accepted.Add(1)
		go f.handle(conn)
	}
}

func (f *fakePLC) handle(conn net.Conn) {
	defer conn.Close()
	for {
		header := make([]byte, 7)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		pdu := make([]byte, binary.BigEndian.Uint16(header[4:6])-1)
		if _, err := io.ReadFull(conn, pdu); err != nil {
			return
		}
		if f.dropNext.CompareAndSwap(true, false) {
			return
		}
		resp := f.answer(pdu)
		out := make([]byte, 7+len(resp))
		copy(out, header[:4])
		binary.BigEndian.PutUint16(out[4:6], uint16(1+len(resp)))
		out[6] = header[6]
		copy(out[7:], resp)
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

func (f *fakePLC) answer(pdu []byte) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	fc := pdu[0]
	a := binary.BigEndian.Uint16(pdu[1:3])
	b := binary.BigEndian.Uint16(pdu[3:5])
	refuse := []byte{fc | 0x80, 0x02}
	switch fc {
	case fcReadCoils, fcReadDiscreteInputs:
		data := make([]byte, (int(b)+7)/8)
		for i := uint16(0); i < b; i++ {
			v, ok := f.bits[fc][a+i]
			if !ok {
				return refuse
			}
			if v {
				data[i/8] |= 1 << (i % 8)
			}
		}
		return append([]byte{fc, byte(len(data))}, data...)
	case fcReadHoldingRegs, fcReadInputRegs:
		data := make([]byte, 2*int(b))
		for i := uint16(0); i < b; i++ {
			v, ok := f.regs[fc][a+i]
			if !ok {
				return refuse
			}
			binary.BigEndian.PutUint16(data[2*i:], v)
		}
		return append([]byte{fc, byte(len(data))}, data...)
	case fcWriteCoil:
		if _, ok := f.bits[fcReadCoils][a]; !ok {
			return refuse
		}
		f.bits[fcReadCoils][a] = b == 0xFF00
		return pdu
	case fcWriteRegister:
		if _, ok := f.regs[fcReadHoldingRegs][a]; !ok {
			return refuse
		}
		f.regs[fcReadHoldingRegs][a] = b
		return pdu
	}
	return []byte{fc | 0x80, 0x01}
}

func (f *fakePLC) setBit(fc byte, a uint16, v bool) {
	f.mu.Lock()
	f.bits[fc][a] = v
	f.mu.Unlock()
}

func (f *fakePLC) setReg(fc byte, a uint16, v uint16) {
	f.mu.Lock()
	f.regs[fc][a] = v
	f.mu.Unlock()
}

func TestReadsAndWrites(t *testing.T) {
	f := newFakePLC(t)
	f.setBit(fcReadDiscreteInputs, 5, true)
	f.setBit(fcReadDiscreteInputs, 6, false)
	f.setBit(fcReadDiscreteInputs, 7, true)
	f.setBit(fcReadCoils, 1, false)
	f.setReg(fcReadHoldingRegs, 3, 1200)
	p := newPLC(f.addr())
	defer p.close()

	bits, err := p.readBits(fcReadDiscreteInputs, 5, 3)
	if err != nil || len(bits) != 3 || !bits[0] || bits[1] || !bits[2] {
		t.Fatalf("bits %v %v", bits, err)
	}
	if err := p.writeCoil(1, true); err != nil {
		t.Fatal(err)
	}
	if bits, _ := p.readBits(fcReadCoils, 1, 1); !bits[0] {
		t.Fatal("the coil was not set")
	}
	if err := p.writeRegister(3, 1500); err != nil {
		t.Fatal(err)
	}
	if regs, err := p.readRegisters(fcReadHoldingRegs, 3, 1); err != nil || regs[0] != 1500 {
		t.Fatalf("register %v %v", regs, err)
	}
}

// Every register shares one connection. Before the lock, two reads at once
// could each take the other's answer; here forty at once must all get their own.
func TestConcurrentReadsGetTheirOwnAnswers(t *testing.T) {
	f := newFakePLC(t)
	for a := uint16(0); a < 40; a++ {
		f.setReg(fcReadInputRegs, a, 1000+a)
	}
	p := newPLC(f.addr())
	defer p.close()
	var wg sync.WaitGroup
	for a := uint16(0); a < 40; a++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				regs, err := p.readRegisters(fcReadInputRegs, a, 1)
				if err != nil {
					t.Error(err)
					return
				}
				if regs[0] != 1000+a {
					t.Errorf("register %d read %d", a, regs[0])
					return
				}
			}
		}()
	}
	wg.Wait()
	if n := f.accepted.Load(); n != 1 {
		t.Errorf("opened %d connections; one is shared", n)
	}
}

func TestReconnectsAfterTheConnectionIsLost(t *testing.T) {
	f := newFakePLC(t)
	f.setBit(fcReadCoils, 1, true)
	p := newPLC(f.addr())
	defer p.close()
	if _, err := p.readBits(fcReadCoils, 1, 1); err != nil {
		t.Fatal(err)
	}
	f.dropNext.Store(true)
	if _, err := p.readBits(fcReadCoils, 1, 1); err == nil {
		t.Fatal("a dropped connection was not reported")
	}
	if _, err := p.readBits(fcReadCoils, 1, 1); err != nil {
		t.Fatalf("not reconnected: %v", err)
	}
	if n := f.accepted.Load(); n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
}

func TestARefusalKeepsTheConnection(t *testing.T) {
	f := newFakePLC(t)
	f.setBit(fcReadCoils, 1, true)
	p := newPLC(f.addr())
	defer p.close()
	if _, err := p.readBits(fcReadCoils, 9, 1); err == nil {
		t.Fatal("an unmapped address was not refused")
	}
	if _, err := p.readBits(fcReadCoils, 1, 1); err != nil {
		t.Fatal(err)
	}
	if n := f.accepted.Load(); n != 1 {
		t.Errorf("a refusal reconnected: %d connections", n)
	}
}

func TestAPLCThatIsOffIsWaitedFor(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	p := newPLC(addr)
	p.timeout = 200 * time.Millisecond
	if _, err := p.readBits(fcReadCoils, 1, 1); err == nil {
		t.Fatal("reading a PLC that is not there succeeded")
	}
}

func reg(kind ioType, address uint16, name string) *Traits {
	return &Traits{IOtype: kind, address: address, name: name}
}

func TestPlanReadsEachKindInOneRequest(t *testing.T) {
	spans := plan([]*Traits{
		reg(DiscreteInput, 7, "beam"), reg(DiscreteInput, 5, "flag"), reg(Coil, 1, "motor"),
		reg(InputRegister, 2, "temp"), reg(InputRegister, 200, "far"),
	})
	if len(spans) != 4 {
		t.Fatalf("%d spans: %+v", len(spans), spans)
	}
	var di span
	for _, s := range spans {
		if s.kind == DiscreteInput {
			di = s
		}
	}
	if di.start != 5 || di.count != 3 || len(di.regs) != 2 {
		t.Errorf("discrete inputs read as %+v", di)
	}
	// 2 and 200 are further apart than one register request may read.
	n := 0
	for _, s := range spans {
		if s.kind == InputRegister {
			n++
		}
	}
	if n != 2 {
		t.Errorf("input registers in %d spans, want 2", n)
	}
}

type published struct {
	mu     sync.Mutex
	values map[string]forms.Form
}

func (p *published) record(t *Traits, f forms.Form) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.values[t.name] = f
}

func TestACyclePublishesEveryRegister(t *testing.T) {
	f := newFakePLC(t)
	f.setBit(fcReadDiscreteInputs, 5, true)
	// 6 is not mapped, so reading 5..7 in one request is refused and the cycle
	// falls back to reading the two one at a time.
	f.setBit(fcReadDiscreteInputs, 7, false)
	f.setReg(fcReadHoldingRegs, 3, 42)
	p := newPLC(f.addr())
	defer p.close()
	got := &published{values: map[string]forms.Form{}}
	pl := newPoller(p, time.Millisecond, []*Traits{
		reg(DiscreteInput, 5, "beam"), reg(DiscreteInput, 7, "flag"), reg(HoldingRegister, 3, "count"),
	}, got.record)
	if err := pl.cycle(time.Now()); err != nil {
		t.Fatal(err)
	}
	if v := got.values["beam"].(*forms.SignalB_v1a); !v.Value {
		t.Error("beam")
	}
	if v := got.values["flag"].(*forms.SignalB_v1a); v.Value {
		t.Error("flag")
	}
	if v := got.values["count"].(*forms.SignalA_v1a); v.Value != 42 {
		t.Errorf("count %v", v.Value)
	}
}

func TestAnUnreachablePLCPublishesNothing(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	p := newPLC(addr)
	p.timeout = 100 * time.Millisecond
	got := &published{values: map[string]forms.Form{}}
	pl := newPoller(p, time.Millisecond, []*Traits{reg(DiscreteInput, 5, "beam")}, got.record)
	if err := pl.cycle(time.Now()); err == nil {
		t.Fatal("a cycle against no PLC succeeded")
	}
	if len(got.values) != 0 {
		t.Fatal("a value was published with the PLC unreachable")
	}
}

func TestHTTPStatusesSayWhatHappened(t *testing.T) {
	f := newFakePLC(t)
	f.setReg(fcReadHoldingRegs, 3, 0)
	p := newPLC(f.addr())
	defer p.close()
	speed := &Traits{plc: p, IOtype: HoldingRegister, address: 3, name: "TargetSpeed"}

	put := func(tr *Traits, body string) int {
		r := httptest.NewRequest(http.MethodPut, "/", bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		tr.access(w, r)
		return w.Code
	}
	if code := put(speed, `{"value": 1500, "version": "SignalA_v1.0"}`); code != http.StatusOK {
		t.Errorf("a good write: %d", code)
	}
	if code := put(speed, `{"value": 70000, "version": "SignalA_v1.0"}`); code != http.StatusBadRequest {
		t.Errorf("a value too big for 16 bits: %d", code)
	}
	if code := put(speed, `{"value": true, "version": "SignalB_v1.0"}`); code != http.StatusBadRequest {
		t.Errorf("a binary signal to a register: %d", code)
	}
	unmapped := &Traits{plc: p, IOtype: HoldingRegister, address: 9, name: "Nothing"}
	if code := put(unmapped, `{"value": 1, "version": "SignalA_v1.0"}`); code != http.StatusBadGateway {
		t.Errorf("a write the PLC refused: %d", code)
	}
	w := httptest.NewRecorder()
	unmapped.access(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusBadGateway {
		t.Errorf("a read the PLC refused: %d", w.Code)
	}
}

// Followable exactly when readable, whatever an older configuration says.
func TestFollowableWhenReadable(t *testing.T) {
	for rights, want := range map[string]bool{"ro": true, "rw": true, "wo": false} {
		s := &components.Service{}
		followable(s, readable(rights))
		if s.SubscribeAble != want {
			t.Errorf("%s: subscribable %v", rights, s.SubscribeAble)
		}
		if want && (s.Heartbeat != defaultHeartbeat || s.FastestHeartbeat != 1) {
			t.Errorf("%s: heartbeat %d, fastest %d", rights, s.Heartbeat, s.FastestHeartbeat)
		}
	}
}
