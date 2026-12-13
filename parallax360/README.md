# mbaigo System: parallax360

## Purpose

parallax360 drives a Parallax ActivityBot 360° whose Propeller board has been
replaced by a **Raspberry Pi 5**. The robot's two Feedback 360° High-Speed
Servos (#900-00360) are commanded by the Pi's hardware PWM and measured by their
own Hall-effect angle sensors.

Sources:
- the servo's datasheet, [#900-00360 v1.2](https://www.pololu.com/file/0J1395/900-00360-Feedback-360-HS-Servo-v1.2.pdf);
- the robot's dimensions, Parallax's
  [Calibrate the ActivityBot 360°](https://learn.parallax.com/courses/propeller-c-programming-with-the-activitybot-360/lessons/calibrate-the-activitybot-360).

It is built from the [parallax](../parallax) system, which drives one
positional servo, and offers its services as the [loader](../loader) does. So
whatever drives the loader (the [gamer](../gamer), the chauffeur) and whatever
maps from its wheels (the [cartographer](../cartographer)) works with the
ActivityBot after a change to a detail in its own configuration.

The cameras and the IMU are other systems' business: the IMU is the
[spiker](../spiker)'s, on I2C.

> **Not yet run on the hardware.** The pulse widths, the feedback signal and
> its decoding are from Parallax's datasheet (#900-00360 v1.2, 9/12/2017), and
> the kernel structures from `<linux/gpio.h>`. The tests drive the whole loop
> against a simulated robot whose servos are weaker than the datasheet, and
> unequally so. The first run on the robot is still to come.

## Conventions

**ISO 8855**, as on the loader and everywhere on the Artitrax: x forward, y to
the left, z up. A positive curvature is a turn **to the left**.

The **reference point** is the middle of the axle, between the two wheels:
`velocity` is that point's speed, and `curvature` is the curvature of that
point's path.

**Forward** is the wheel's own sense of forward, so a wheel rolling the robot
forward reads positive `speed`, and its `distance` grows, whichever way its
shaft turns. The two servos face away from each other, so to roll forward the
left shaft turns counterclockwise and the right shaft clockwise, seen facing
each horn. The configuration says so, per wheel.

## Assets and services

| asset | what it is |
|---|---|
| `Vehicle` | who drives, and what the robot as a whole is told to do |
| `Left`, `Right` | the two servos (`NodeID` 1 and 2) |

| service | on | what it is |
|---|---|---|
| `control` | `Vehicle` | **PUT** `1` to take control, `0` to release it; **GET** `1` if you have it |
| `stop` | `Vehicle` | **PUT** `1` to stop the robot, whoever is driving; **GET** `1` while stopped |
| `velocity` | `Vehicle` | m/s of the middle of the axle, negative in reverse; **PUT** needs control |
| `curvature` | `Vehicle` | 1/m, positive left; **PUT** needs control |
| `speedLimit` | `Vehicle` | the largest velocity accepted, 0.35 m/s by default |
| `curvatureLimit` | `Vehicle` | the tightest curvature accepted, 18.9 /m by default |
| `setpoint` | each wheel | **GET** what the wheel is commanded to; **PUT** commands it directly, rev/min forward, and needs control |
| `speed` | each wheel | rev/min forward, measured by the servo's angle sensor |
| `travel` | each wheel | revolutions forward since parallax360 started |
| `distance` | each wheel | meters rolled forward since parallax360 started |

`speed`, `travel` and `distance` can be followed rather than polled. They are
published ten times a second, with a one-second heartbeat when nothing
changes, and stamped with when the reading was made. A follower can then tell a
wheel at rest from a sensor gone quiet. They answer `503` when the sensor has
said nothing for `feedbackStaleMs`: the setpoint is no stand-in for a
measurement.

A wheel's `setpoint` takes both wheels off the vehicle-level command. The
other wheel keeps what the command last gave it. Opposite setpoints, `30` and
`-30`, turn the robot on the spot, which no curvature can.

`curvatureLimit` is two over the track by default: a turn about the inner
wheel, which then stands still. Anything tighter would turn the inner wheel
backwards.

## Who drives

The rules are the loader's, and so is the code (`helm.go`). See the loader's
[Who drives](../loader/README.md#who-drives) for the reasoning. In short:

- One system drives at a time, and it takes control first, with `PUT control 1`.
  Anyone else's commands are refused with `409`, naming who has control.
- **The robot starts stopped**, and only a system with `priority` (by default
  `gamer`, a person) can take control after a stop.
- **Anyone can stop it**, with `PUT stop 1`.
- **If the system in control says nothing for `safetyStopMs` (500 ms), that is a
  stop**, not a handover.
- Who is who comes from the caller's certificate. On a bench with no
  certificates at all, every caller counts as the same pilot with priority, so
  `curl` can drive it. parallax360 logs that control then protects nothing.

## How the wheels are driven

Fifty times a second, once per control pulse:

1. If the pilot has gone silent, that is a stop.
2. A vehicle-level command becomes two wheel speeds. The left wheel rolls
   `v(1 − κ·b/2)` and the right `v(1 + κ·b/2)`, with `b` the track. If the outer
   wheel would exceed `maxWheelRPM`, both are slowed in proportion, so the curve
   is kept and only speed is given up.
3. Each wheel's target is ramped at `accelRPMPerSecond`.
4. Each wheel **follows a position, not a speed**. A reference angle advances
   at the ramped speed. The pulse is the datasheet's width for that speed,
   corrected in proportion to how far the wheel is behind the reference and to
   the integral of that lag:

   | pulse | shaft |
   |---|---|
   | 1280 … 1480 µs | clockwise, 140 … 0 rev/min |
   | 1480 … 1520 µs | stopped |
   | 1520 … 1720 µs | counterclockwise, 0 … 140 rev/min |

   Following a position is what makes "straight" straight. Two speed loops that
   are each a little off add up to a heading that drifts. The integral is what
   learns each servo's own difference from the table. Without it, servos 16 %
   and 11 % weaker than the table held a lasting 1.3° of heading in the
   simulation. With it, the wheels end within half a millimeter of each other.
5. At rest the pulse is 1500 µs, the middle of the deadband, and no position is
   held. A servo holding a position against its deadband buzzes back and forth
   around it.

**The robot stops itself**, as though `stop` had been put, and says why in the
log, when:

- a wheel's feedback says nothing for `feedbackStaleMs` (100 ms, about a
  hundred readings) while the wheel is meant to move;
- a wheel stays a twentieth of a turn behind its reference for `stallMs` (one
  second), because it is blocked or stalled, or because its yellow wire is on
  the other wheel's GPIO;
- a wheel turns against its command for 300 ms, as one does whose sensor is
  read for the other wheel.

A stop the robot made is cleared as any stop is: a system with priority takes
control, which is a person deciding the robot is fit to drive.

### Reading the angle

Each servo's yellow wire carries a 3.3 V PWM signal at 910 Hz whose duty cycle
is the shaft's angle. It runs from 2.9 % at the origin to 97.1 % approaching
one clockwise revolution (datasheet pages 3 and 4). The kernel timestamps both
edges in its interrupt handler, through the GPIO character device. A rise, a
fall and the next rise make one cycle:

- A cycle is used only if no edge was lost in between (the line's sequence
  numbers say so) and it lasts 1000 to 1200 µs, the window Parallax's own
  example accepts.
- The angle is unwrapped the shortest way round, which is never wrong: at
  140 rev/min the shaft turns a three-hundredth of a turn in a cycle.
- An angle that jumps farther than any servo could have turned is a late
  interrupt, and it is refused. Five in a row are believed.

`speed` is the change in position over the last 50 ms.

## Connecting it

### What goes where

Each Feedback 360° has a three-wire cable (black ground, red power, white
control) and a separate yellow feedback wire. The control and feedback signals
are 3.3 V logic and connect to the Pi directly. Power does not come from the Pi.

| wire | Left servo | Right servo |
|---|---|---|
| white (control) | **GPIO 18**, pin 12 | **GPIO 19**, pin 35 |
| yellow (feedback) | **GPIO 23**, pin 16 | **GPIO 24**, pin 18 |
| red (Vservo) | servo battery + | servo battery + |
| black (ground) | servo battery − **and** a Pi ground | the same |

```
Raspberry Pi 5 header (pin 1 is the square pad, at the end away from the USB ports)

           3V3  (1) (2)  5V
   SDA  GPIO 2  (3) (4)  5V              <- the spiker's IMU: SDA, SCL, 3V3, GND
   SCL  GPIO 3  (5) (6)  GND  ---------- ground, common with the servo battery
                     ...
                    (11) (12) GPIO 18 --- Left  white  (control, PWM0 channel 2)
                    (13) (14) GND
                    (15) (16) GPIO 23 --- Left  yellow (feedback)
                    (17) (18) GPIO 24 --- Right yellow (feedback)
                     ...
   Right white ---- GPIO 19 (35) (36)
                     ...
```

The Pi's pins avoid what the robot's other systems use:
- I2C1 on GPIO 2 and 3, for the IMU;
- SPI0 on GPIO 7 to 11, should the IMU be wired for SPI instead;
- the UART on GPIO 14 and 15.

The cameras are on the Pi 5's two CSI connectors and use no header pins.

**Hardware PWM is on GPIO 12, 13, 18 and 19 only** (`controlGPIO`). The
feedback can be on any free GPIO (`feedbackGPIO`).

### Power

- **The servos from the robot's battery, never from the Pi's 5 V.** Parallax
  rates them for 5 to 8.4 V, with **5.8 to 8 V recommended for speed control**,
  and each draws 150 mA moving and 1.2 A stalled (datasheet page 1). Two
  stalled servos on the Pi's 5 V rail would brown out the Pi, and 5 V is below
  the speed-control range anyway. The ActivityBot's pack of five AA cells,
  about 7.5 V with alkaline cells and 6 V with NiMH, is in range.
- **The Pi 5 from its own supply**: a 5 V, 5 A USB-C supply on the bench, or a
  5 V regulator or power bank on the robot that can deliver what the Pi and two
  cameras draw. The Pi 5 asks for 5 A. On a 3 A supply it limits its USB ports,
  which the cameras on CSI do not use.
- **One common ground.** The battery's negative and a Pi ground pin must be
  connected, or the Pi's 3.3 V pulses mean nothing to the servos and their
  feedback means nothing to the Pi.

**Recommended:** a 1 kΩ resistor in series with each yellow wire. A servo
powered while the Pi is off would otherwise push current into an unpowered GPIO
through its protection diodes. At 910 Hz the resistor costs nothing in timing.

## Setting up the Pi 5

1. **Enable the PWM** on GPIO 18 and 19. Add this to
   `/boot/firmware/config.txt`, then reboot:
   ```
   dtoverlay=pwm-2chan
   ```
   `ls /sys/class/pwm/` should then show `pwmchip0`, or `pwmchip2` on kernels
   before 6.12. parallax360 finds the right one, the chip with four channels.
2. **Put the user in the `gpio` group**, which owns both `/sys/class/pwm` and
   `/dev/gpiochip*`:
   ```bash
   sudo usermod -aG gpio $USER   # then log out and back in
   ```
   Not `sudo`. A system started with sudo cannot be attested by a maitreD
   running as anyone else, so it is never certified (see the
   [parallax](../parallax) README).
3. The feedback lines need no overlay. If a line is already taken, by another
   program or an overlay that claims the pin, parallax360 says so and stops.

## Checking it before it drives

**Lift the robot so its wheels turn freely.** With no certificates on the
bench, `curl` has priority:

```bash
P=http://<pi>:20159/parallax360
put() { curl -s -X PUT "$P/$1" -H "Content-Type: application/json" \
             -d "{\"value\": $2, \"version\": \"SignalA_v1.0\"}"; }

put Vehicle/control 1

# the left wheel at 30 rev/min for five seconds
end=$((SECONDS+5))
while [ $SECONDS -lt $end ]; do
  put Left/setpoint 30 >/dev/null
  curl -s $P/Left/speed | grep -o '"value": *[-0-9.]*'   # about 30
  sleep 0.2
done
```

**Keep commanding.** One command lasts `safetyStopMs`, and after half a second
of silence the robot stops itself. That is why the loop repeats the setpoint.
When the loop ends the wheel stops, which tests the safety stop too.
`put Vehicle/stop 1` stops it at once. Then do the same for `Right`.

- **The wheel rolls backward**, and `speed` still reads positive: `forward` is
  wrong for that wheel. Change it between `"counterclockwise"` and
  `"clockwise"`. Nothing in the software can catch this one, because the
  command and the measurement turn together. Only your eye can.
- **The other wheel turns:** the white wires are swapped. Swap `controlGPIO`.
- **It stops at once, and the log says the wheel turns against its command or
  is held back:** the yellow wires are swapped. Swap `feedbackGPIO`.
- **`speed` answers 503:** that yellow wire is not connected, or not to the
  GPIO in the configuration.

Then on the floor: `velocity` 0.1 with `curvature` 0 should go straight, and
`curvature` 5 should curve left with a radius of 20 cm.

**Measure the wheels, then the track**, as Parallax advises for their own
firmware. Measure the wheels first, because the track is worked out from them:

1. **The wheels.** Drive the robot straight along a tape measure for a meter or
   more. The circumference is the distance measured divided by the mean of the
   two wheels' `travel`. Set it as `wheelCircumferenceMeters`.
2. **The track.** Turn the robot on the spot with opposite setpoints, `30` and
   `-30`, for a whole number of turns `N`, counted against a line on the floor.
   Each wheel then rolls `π·b·N`, so the track is
   `b = (|distanceLeft| + |distanceRight|) / (2π·N)`, with the distances taken
   from before to after. Set it as `trackMeters`.

## Driving it with the gamer

The gamer finds its vehicle by details. Point it at this one, and steer by
curvature:

```json
"traits": [{
    "vehicle": { "Model": ["activitybot360"] },
    "steering": "curvature",
    "maxSpeedMetresPerSecond": 0.3,
    "maxCurvature": 10
}]
```

## Mapping with the cartographer

The cartographer reads each wheel's `distance` by `NodeID`. Its defaults, 1 and
2, are the ActivityBot's left and right. Give it the robot's model and track:

```json
"odometry": {
    "vehicle": { "Model": ["activitybot360"] },
    "trackMetres": 0.1058,
    "maxWheelSpeedMetresPerSecond": 0.5
}
```

## Configuration

The traits of the one configured asset (`Drivetrain`), from which the three
are made:

| trait | default | |
|---|---|---|
| `wheels` | Left on GPIO 18/23, Right on 19/24 | per wheel: `name`, `nodeID`, `side`, `controlGPIO`, `feedbackGPIO`, `forward` |
| `wheelCircumferenceMeters` | 0.208 | Parallax's figure; measure yours |
| `trackMeters` | 0.1058 | Parallax's figure, "will vary slightly" with each chassis |
| `maxWheelRPM` | 100 | the fastest a wheel is driven; Parallax rates the servo for 120 under feedback control |
| `maxCurvature` | 2 / track | the tightest curve accepted |
| `accelRPMPerSecond` | 300 | 0 to full speed in a third of a second |
| `positionGainPerSecond` | 6 | how hard a lag is corrected: a tenth of a turn behind is driven 0.6 turns a second faster |
| `integralGainPerSecondSquared` | 6 | how fast a lasting lag is made up |
| `safetyStopMs` | 500 | how long the pilot may say nothing |
| `feedbackStaleMs` | 100 | how old a wheel's angle may be |
| `stallMs` | 1000 | how long a wheel may be held back |
| `priority` | `["gamer"]` | who may take control after a stop |
| `servo` | 1500, 20, 220, 140 | `stopMicroseconds`, `deadbandMicroseconds`, `fullMicroseconds`, `rpmAtFull`: the datasheet's table |

The `servo` table need only be close. The loop corrects what it gets wrong, and
a closer table only means less correcting.

`velocity`'s limit is `maxWheelRPM` converted to m/s through the wheel's
circumference: 0.35 m/s by default.

## Not yet done

- **Run on the robot.** Everything above was tested against a simulation.
- **The gains, against the real servos.** The servo's own response time is not
  in the datasheet. The defaults are well inside what a 50 Hz loop allows, and
  they may prove slow.
- **The battery.** The servos slow as it drains. The integral makes that up
  within `maxIntegralRPM`, 40 rev/min, and the speed limit leaves room. A low
  battery is noticed only as a stall.
- **The helm is a copy of the loader's.** Two vehicles now share it, and it
  belongs in mbaigo.

## Compiling

```bash
go build -o parallax360_amac .                          # this machine, for the tests
GOOS=linux GOARCH=arm64 go build -o parallax360_rpi64 . # the Pi 5
```

Run it from its own directory. On the first run it writes `systemconfig.json`
and stops, so the configuration can be edited.
