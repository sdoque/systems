# mbaigo System: Modboss

## Purpose
This system offers as services specific digital input and outputs (discrete inputs and coils) as well as analog (16 bits) registers holding registers and input registers.

The system was named Modboss because the system has a Modbus client as unit asset and the server on the PLC was called a slave.

## Compiling
The module's *go.mod* is in the repository. To run the code, type ```go run .``` within this directory.

It is **important** to start the program from within it own directory (and each system should have their own directory) because it looks for its configuration file there. If it does not find it there, it will generate one and shutdown to allow the configuration file to be updated.

The configuration and operation of the system can be verified using the system's web server using a standard web browser, whose address is provided by the system at startup.

## The register map

The PLC is an interface, not a thing: what is wired to each register is the
asset. Modboss therefore creates **one unit asset per register**, not one for the
PLC, and the single `unit_assets` entry in `systemconfig.json` describes the
connection while its `register_map` describes the devices behind it.

Each entry is a comma-separated string:

```
address,name,rights,dataType[,functionalLocation]
```

| Field | Required | Meaning |
|-------|----------|---------|
| `address` | yes | Modbus address within its register kind, e.g. `00001` |
| `name` | yes | Becomes the unit asset's name and its service definition |
| `rights` | yes | `ro`, `rw` or `wo` — see below |
| `dataType` | yes | `Boolean`, `16-bit INT`, … |
| `functionalLocation` | no | Where the device is; defaults to the PLC's |

```json
"register_map": {
    "coil": [
        "00001,Slider1_Motor_Forward,rw,Boolean,LoadingStation"
    ],
    "discreteInput": [
        "00005,Slider1_PhotoSensor,ro,Boolean,LoadingStation",
        "00003,EmergencyStop,ro,Boolean"
    ]
}
```

**`rights` decides the mission.** A register that can only be read observes the
process and becomes `measurement`; one that can be written acts on it and becomes
`actuation`. Nothing declares this separately, so the classification the
authorizer evaluates cannot drift away from what the register actually permits.
An unrecognized value stops the system at startup rather than producing an asset
with no mission.

**`functionalLocation` is per device.** The PLC sits in a cabinet while the
devices wired to it are spread across the plant, so a photo sensor that stops
working has to be locatable from its registration alone. A four-field entry
remains valid and means the device is wherever its PLC is, which is right for
anything inside the cabinet and wrong for anything outside it.

## Following a register

Every readable register (`ro` or `rw`) can be followed: a consumer that asks
for its service with `Accept: text/event-stream` gets the current value at
once and then one event each time it changes, instead of polling modboss. A
light beam or a status flag can then trigger another system within a poll
period of happening.

Modbus TCP has no push, so modboss still polls the PLC, once per `pollMs`
(50 by default) for all registers together. It makes one request per register
kind per cycle when the addresses lie close together, and falls back to one
per register when the PLC refuses a range that has unmapped addresses in it.
The publisher then tells subscribers only about changes:

| register | sent when |
|---|---|
| coil, discrete input | it flips (needs mbaigo with `SignalB_v1a.DistanceFrom`, after v0.4.4; with v0.4.4 every poll is sent) |
| holding, input register | it moves by the service's `threshold`; 0, the default, means any change |

A stream that has said nothing for `heartbeat` seconds (5 by default) repeats
the value, so a subscriber can tell a steady input from a modboss that has
gone. A subscriber may ask for its own heartbeat and threshold in the query
string, within `fastestHeartbeat` and `finestThreshold`.

**A short pulse can be missed.** A beam interrupted for less than `pollMs` may
fall between two polls and never be seen. When every part must be counted,
let the PLC do it: latch the interruption until it is read, or count it in a
register, and follow the count. A count cannot be missed; the next poll
carries it.

**While the PLC is unreachable nothing is published.** The heartbeat goes on
repeating the last value read, with the time it was read, so a consumer can
see how old it is. modboss logs when the PLC stops answering and when it
answers again, not every failed poll. It reconnects by itself, and it starts
even when the PLC is off, waiting for it, which is what happens after a power
cut when the Pi is up first.

**One connection, one exchange at a time.** Every register, the poller and
every HTTP request share one connection to the PLC, and each request waits
for its own answer, matched by transaction ID. A read the PLC cannot answer
returns 502 Bad Gateway; a write the PLC refuses returns 502, and a value that
does not fit the register (a binary signal to a register, a number outside
0–65535) returns 400. A failed write used to be answered 200.

To build the software for one's own machine,
```go build -o modboss_imac```, where the ending is used to clarify for which platform the code is for.


## Cross compiling/building
The following commands enable one to build for different platforms:

- Raspberry Pi 64: ```GOOS=linux GOARCH=arm64 go build -o modboss_rpi64 .```


One can find a complete list of platform by typing *‌go tool dist list* at the command prompt

If one wants to secure copy it to a Raspberry pi,
`scp modboss_rpi64 jan@192.168.1.6:mbaigo/modboss/` where user is the *username* @ the *IP address* of the Raspberry Pi with a relative (to the user's home directory) target *mbaigo/modboss/* directory.


---

Installing OpenPLC Runtime on Raspberry Pi 5
Prerequisites
Make sure your Raspberry Pi 5 is running Raspberry Pi OS (64-bit) and is up to date:
```bash
sudo apt update && sudo apt upgrade -y
```

Step 1 — Clone the OpenPLC Runtime Repository
```bash
git clone https://github.com/thiagoralves/OpenPLC_v3.git
cd OpenPLC_v3
```

Step 2 — Run the Installer
```bash
sudo ./install.sh linux
```

This will take 10–20 minutes as it compiles everything from source. It installs all dependencies automatically, including the web server, Modbus libraries, and the PLC runtime engine.


Step 3 — Start the OpenPLC Runtime
Once installation is complete, start the service:
```bash
sudo service openplc start
```

To enable it to start automatically on boot:
```bash
sudo systemctl enable openplc
```

---

### Step 4 — Access the Web Interface

Open a browser (on the Pi or any device on the same network) and navigate to:
```
http://<your-pi-ip-address>:8080
```
```
Username: openplc
Password: openplc
```

You can find your Pi's IP with: ```hostname -I```


Step 5 — Enable Modbus TCP

Log into the web interface.
Go to Settings in the left menu.
Scroll to Slave Devices → find Modbus TCP
Check Enable Modbus TCP Slave
Default port is 502 (you may need sudo privileges for ports below 1024)
Click Save — the runtime will restart automatically


Step 6 — Upload Your First PLC Program

Go to Programs → Upload Program
Upload a .st (Structured Text) or .xml (ladder logic from OpenPLC Editor) file
Click Run to start execution

```
PROGRAM ConveyorControl
VAR
    (* Internal timer for 1-second ticks *)
    SecondTimer     : TON;
    Tick            : BOOL;
END_VAR
VAR
    ConveyorStart   AT %QX0.0 : BOOL;
    ConveyorStop    AT %QX0.1 : BOOL;
    EmergencyStop   AT %QX0.2 : BOOL;
    MotorRunning    AT %IX0.0 : BOOL;
    LimitSwitch     AT %IX0.1 : BOOL;
    OverloadDetect  AT %IX0.2 : BOOL;
    TargetSpeed     AT %QW0   : INT;
    CurrentSpeed    AT %QW1   : INT;
    BatchCounter    AT %QW2   : INT;
    TempSensor2     AT %IW1   : INT;
    VibrationSensor AT %IW2   : INT;
END_VAR

(* --- 1-second pulse using TON timer --- *)
SecondTimer(IN := NOT SecondTimer.Q, PT := T#1000ms);
Tick := SecondTimer.Q;

(* --- Count up registers every second --- *)
IF Tick THEN
    IF BatchCounter >= 9999 THEN
        BatchCounter := 0;
    ELSE
        BatchCounter := BatchCounter + 1;
    END_IF;

    IF TargetSpeed >= 1000 THEN
        TargetSpeed := 0;
    ELSE
        TargetSpeed := TargetSpeed + 10;
    END_IF;

    ConveyorStart := NOT ConveyorStart;
END_IF;

(* --- Safety logic --- *)
IF EmergencyStop THEN
    ConveyorStart := FALSE;
    ConveyorStop  := TRUE;
END_IF;

(* --- Derived outputs --- *)
MotorRunning := ConveyorStart AND NOT ConveyorStop;
CurrentSpeed := TargetSpeed;

END_PROGRAM


CONFIGURATION Config0

  RESOURCE Res0 ON PLC
    TASK Main(INTERVAL := T#20ms, PRIORITY := 0);
    PROGRAM Inst0 WITH Main : ConveyorControl;
  END_RESOURCE

END_CONFIGURATION
```


You can download the OpenPLC Editor on your PC from openplcproject.com to write and compile ladder logic programs.
