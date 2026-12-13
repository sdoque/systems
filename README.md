# mbaigo systems as building blocks

The Arrowhead Framework is used to compose a *system of systems* for a specific purpose.
At the same time, a system of systems is a system itself, with emerging behaviors. (Synecdoque is a figure of speech in which a part is made to represent the whole or vice versa.)

It is similar to building with LEGO: the same set of building blocks can be assembled into different solutions (e.g., a plane or a car), and the final assembly represents a distinct functional concept. For example, to build a climate control solution, you would select and integrate systems such as a temperature sensor system, a valve (actuator) system, and a thermostat/control system.

An Arrowhead system of systems—also called a *local cloud*—is dynamic: systems may join or leave during operation. This is possible because Arrowhead relies on *service-oriented architecture (SOA)*. Each system exposes one or more services that other systems can consume.

A *service* is an externally accessible function provided by a system, typically representing the capabilities of its underlying asset. For example:

* A temperature sensor system has a physical sensor as its asset. The sensor’s function is to measure temperature, and the system exposes that measurement as a temperature service.
* A database system has a database as its asset. The system exposes operations such as create, read, update, and delete (CRUD) as services.

To enable service discovery, each provider system registers its services with the *Service Registrar*, whose asset is the service registry. When a consumer system wants to use a service, it asks the *Orchestrator* how to reach the desired service.

The Orchestrator queries the Service Registrar to check whether the requested service is currently registered (i.e., available). If it is available, the Orchestrator returns the service endpoint (URL) to the consumer. The consumer then communicates directly with the provider using that URL.

```mermaid
sequenceDiagram
    autonumber
    participant SP as Service Provider
    participant SR as Service Registrar
    participant OR as Orchestrator
    participant SC as Service Consumer

    %% Registration phase
    SP->>SR: Register services (service definition + endpoint metadata)
    SR-->>SP: Return registration ID

    %% Discovery / orchestration phase
    SC->>OR: Request desired service (service query)
    OR->>SR: Lookup service availability + endpoint
    SR-->>OR: Return service URL (endpoint)
    OR-->>SC: Provide service URL

    %% Consumption phase
    SC->>SP: Invoke service at URL (request execution)
    SP-->>SC: Service response (result)
```

## Collections of systems that rely on the mbaigo module

### Core systems

| System | Description |
|---|---|
| `orchestrator` | Matches service consumers with providers by returning the URL of a currently available and authorized service |
| `esr` | Ephemeral Service Registrar — lightweight in-memory alternative to a database-backed registrar, keeps track of currently available services |

A local cloud needs a registrar and an orchestrator. The three below are optional
and each raises what the cloud can protect against; a cloud without them works,
and says so. See [SECURITY.md](SECURITY.md) for what to deploy and what each
level actually protects, and [DEPLOYMENT.md](DEPLOYMENT.md) for how a
technician stands a cloud up — on one host, two, or more with the CA on its
own — and what it looks like when it has gone wrong.

| System | What it adds |
|---|---|
| `ca` | Issues the certificates that give every system a verifiable identity |
| `maitreD` | Attests a requesting binary's hash against the CA-mastered whitelist before the CA signs for it, and reports how loaded its host is |
| `authorizer` | Decides which system may use which service, and mints the access token that proves it |
| `quartermaster` | Keeps a host's systems at the release its cloud follows: installs from a signed manifest in a fixed order, checks each comes back certified, rolls back one that does not, and reports what runs |

### Sensors and gateways

| System | Description |
|---|---|
| `ds18b20` | Reads temperature from 1-wire DS18B20 sensors attached to a Raspberry Pi GPIO |
| `spiker` | Reads an ICM-20948 inertial sensor on a Raspberry Pi's I2C or SPI bus: acceleration, angular velocity and magnetic field as vectors, and the die temperature |
| `beekeeper` | Exposes ZigBee devices paired to a RaspBee II / deCONZ gateway (plugs, lights, sensors) as Arrowhead services |
| `meteorologue` | Exposes Netatmo weather station modules (indoor, outdoor, rain, wind) as Arrowhead services |
| `weatherman` | Exposes a Davis Vantage Pro 2 weather station connected via USB serial as Arrowhead services |
| `modboss` | Reads and writes Modbus coils, discrete inputs, holding and input registers over TCP, and streams the readable ones as they change |
| `revolutionary` | Reads digital/analog inputs and writes digital outputs on a RevPi Connect 4 PLC |
| `uaclient` | Browses an OPC UA server and exposes its nodes as readable (and where supported, writable) Arrowhead services |
| `telegrapher` | Bridges MQTT topics into the Arrowhead local cloud — subscribes to topics (GET) and publishes to them (PUT) |
| `busdriver` | Reads OBD-II signals from a vehicle via SocketCAN (Waveshare RS485 CAN HAT on Raspberry Pi); each configured PID becomes one Arrowhead service |
| `sailor` | Reads NMEA 2000 signals from a vessel's CAN bus via SocketCAN (SK Pang PiCAN-M HAT on Raspberry Pi); each configured PGN field becomes one Arrowhead service |

### Actuators

| System | Description |
|---|---|
| `parallax` | Controls a standard servo motor with PWM; exposes a rotation service (GET current position, PUT new position) |
| `parallax360` | Drives a Parallax ActivityBot 360° from a Raspberry Pi 5: two Feedback 360° servos by hardware PWM, measured by their own angle sensors; wheels and a vehicle served as the loader serves them |
| `parallax4` | Controls four independent PWM servo motors; exposes a rotation service per channel |

### Mobile machines

The Artitrax mini wheel loader, driven by hand or by software, and mapping as it
goes. The loader is the vehicle; everything above it speaks in velocity and
curvature, with left positive (ISO 8855), and knows nothing of the machine.

| System | Description |
|---|---|
| `loader` | The vehicle: drives the wheel and waist motors over CAN, reads the encoders and the articulation sensor, owns the geometry, kinematics and steering limits, and decides which one system may drive |
| `gamer` | Drives the loader by hand from a game controller; the pilot with priority, which can take control from software and stop the vehicle whoever is driving |
| `guetteur` | Reads a LightWare SF45/B scanning LiDAR over serial and exposes each sweep, and the clearance ahead, as services |
| `vigie` | Reads a Livox Mid-360 3D LiDAR and its built-in IMU over Ethernet: a 360° scan in the guetteur's form, the clearance ahead at any height the vehicle could hit, the rate of turn and the tilt. Not yet run against the device |
| `cartographer` | Builds an occupancy map from the guetteur's sweeps and the loader's wheel travel (SLAM front end), and reports where the scanner is in it |

### Imaging

| System | Description |
|---|---|
| `filmer` | Captures a still image from a connected camera and saves it as a file |
| `photographer` | Captures a still image from a connected camera and provides a live video stream |
| `recognizer` | Runs YOLOv8 object detection on camera frames and exposes detection results as a service |

### Analytics and control

| System | Description |
|---|---|
| `thermostat` | PI controller that consumes a temperature service and drives a servo motor to a target setpoint |
| `ethermostat` | P-controller that discovers electrical heating plugs (via beekeeper) and matching temperature services (via meteorologue) by functional location, and switches each plug on or off to maintain a per-heater setpoint |
| `leveler` | Consumes a temperature and a servo position service to maintain a setpoint via feedback control |
| `flattener` | Adjusts a thermostat setpoint inversely to the electricity spot price to flatten peak energy demand |
| `collector` | Ingests time-series signals from other services into an InfluxDB database |
| `emulator` | Replays historical signals stored in JSON, XML, or CSV files as live Arrowhead services |
| `nurse` | Monitors asset measurements and reports anomalies to a SAP system as maintenance notifications |
| `sapper` | Simulates a SAP PM/MM system — receives maintenance notifications and exposes order creation and status as services |

### Order management

| System | Description |
|---|---|
| `clerk` | Browser-based order entry front-end for pen holder orders; validates inputs, forwards orders to Tracker, and proxies lookups back to the browser |
| `tracker` | Persists pen holder orders in a SQLite database; exposes a REST service for creating, updating, and retrieving orders; order lookup requires both order number and email address |

### Dashboard

| System | Description |
|---|---|
| `beehive` | Web dashboard that discovers all OnOff services in the local cloud and presents them as toggle switches |

### Modeling and documentation

| System | Description |
|---|---|
| `cloudmodel` | Assembles SysML v2 BDD/IBD models of all systems currently registered in the local cloud |
| `kgrapher` | Assembles OWL/RDF knowledge graph ontologies of all systems in the local cloud |
| `painter` | Draws the local cloud, its hosts, systems and the services connecting them, as a page an operator can zoom from cloud to service |
| `democrat` | Bridges the Arrowhead local cloud knowledge graph to FA³ST Asset Administration Shells (AAS) |
| `assessor` | Derives the cloud's failure modes and effects from its knowledge graph and scores them against the owner's valuation, as a CSV an engineer can diff month to month |

### Learning

| System | Description |
|---|---|
| `Drafter` | Skeleton / template system for students; demonstrates the stateless handler pattern and the channel tray pattern side by side |

---

## Abbreviations used above

The tables name the technologies each system speaks to. In full, and in the
sense meant here:

| Abbreviation | In full |
|---|---|
| AAS | Asset Administration Shell — the Industry 4.0 digital-twin format |
| ISO 8855 | The road-vehicle axis convention: x forward, y left, z up, turning left positive |
| LiDAR | Light detection and ranging, a laser rangefinder; the SF45/B sweeps one across an arc |
| BDD, IBD | Block definition diagram and internal block diagram, the two SysML v2 structure views |
| CAN | Controller Area Network, the vehicle and machine bus |
| GPIO | General-purpose input/output, the Raspberry Pi's pin header |
| HAT | Hardware Attached on Top, the Raspberry Pi add-on board form factor |
| MQTT | Message Queuing Telemetry Transport, the publish-subscribe protocol |
| NMEA 2000 | The marine instrument network standard, carried over CAN |
| OBD-II | On-Board Diagnostics, the vehicle diagnostic interface |
| OPC UA | Open Platform Communications Unified Architecture, the industrial interoperability standard |
| OWL, RDF | Web Ontology Language and Resource Description Framework, the knowledge-graph languages |
| PGN | Parameter Group Number, an NMEA 2000 message identifier |
| PID | Parameter Identifier, an OBD-II signal code — *not* the control algorithm of the same three letters |
| PLC | Programmable logic controller |
| PWM | Pulse-width modulation, how a servo is commanded |
| REST | Representational State Transfer, the resource-oriented style these services follow |
| RTU | Remote Terminal Unit, the serial form of Modbus |
| SAP PM/MM | The Plant Maintenance and Materials Management modules of SAP |
| SLAM | Simultaneous localization and mapping: building a map while working out where one is in it |
| SysML | Systems Modeling Language |

`PID` is the one worth reading twice. In `busdriver` it is a Parameter
Identifier, the code naming one vehicle signal. In control engineering the same
letters mean proportional-integral-derivative, a control algorithm. The two are
unrelated, and both senses appear in the tables above.

---

## Background

The design philosophy behind these systems — how unit assets, services, and the
channel tray pattern fit together — is described in:

> van Deventer, J. A. (2025). *A Model Based Implementation of an IoT Framework*.
> Zenodo. <https://doi.org/10.5281/zenodo.18504110>