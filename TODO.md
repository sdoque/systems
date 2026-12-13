# To do

Things found and not yet done, so they are not carried in somebody's head. A
problem diagnosed in one afternoon and left for another is easily lost when the
work branches, which is what this file is for.

Add to it when something is found and not fixed in the same breath. Take things
off it by doing them, not by deciding they no longer matter — if they do not,
say why here and then delete the entry.

## Now redundant, to be removed

- **The ESR's hand-rolled `syslist` backfill** (`esr/thing.go`, in `newResource`).
  The framework fills a configured asset's services from its template now
  (`usecases.fillServicesFromTemplates`), which covers a service the file has
  never heard of — exactly this case. The special case was left in place rather
  than removed on the same day the general fix landed. Remove it, and let the
  ESR's own test for a declared `syslist` prove the general path works.
  Still there after the failover work of 30 August, and now with a second
  reason to remove it: a standby refuses reads, so a backfill that reads a
  standby's list gets the referral and nothing else.

## Unexplained

- **`tls: bad record MAC` on a subscription stream.** Seen twice in three
  minutes on the testbed, 18 August, on the thermostat following the ds18b20's
  temperature over HTTPS:

      following temperature ended (local error: tls: bad record MAC)

  The fallback did its job — it polled, then resumed — so nothing stopped, and
  that is exactly why it is worth chasing before it is relied upon. A bad record
  MAC is a TLS integrity failure: the receiver could not authenticate a record.
  On a wired LAN that is not ordinary corruption, and the usual software cause
  is two goroutines writing one TLS connection. Nothing in the publisher or the
  follower obviously does that, so it is not diagnosed.

  Worth trying: whether it happens over plain HTTP as well (which would rule TLS
  out), whether it correlates with the sensor's empty reads, and whether a
  second consumer following the same service makes it more frequent.

## Security

- **`/kgraph` and `/smodel` are governed by authentication only.** They now
  refuse a caller this cloud's CA did not enroll (`enrolled` in
  `mbaigo/usecases/servers_handlers.go`), which was the cheaper half. What is
  left is registering them as services, so that which enrolled system may read
  a system's ontology is a policy decision with a token, like every other read.
- **`nurse` names a public triple store.** `nurse/thing.go` has
  `GraphDB_URL: "http://13.79.36.131:7200/repositories/arrowhead-skoghall-v2"`
  as a template default: a public address, plain HTTP, no credentials.
- **A policy cannot say "heaters only", so the cottage lets the ethermostat
  switch the bathroom light.** Found 27 September 2026. The deployed rule is
  `{"subject": "ethermostat", "missions": ["actuation"], "actions": ["read",
  "write"]}`: every actuation asset, with no service selector, no
  `must_match_attribute` and no denials. The light was switched with valid
  tokens during the crossed-binding incident (`cottage-light-incident.md` in
  the notes), and the beehive has the same rule the other way round, so it may
  write to the heater plugs. The ethermostat now refuses anything but its own
  plug, so the authorizer is the second line of defense, and on this point it
  provides none.

  The policy language cannot express the rule. A light and a heater plug both
  offer `on_off`. `must_match_attribute` pairs the subject's attribute with the
  asset's, and a bathroom light shares the bathroom heater's
  `FunctionalLocation`. Nothing in a rule selects assets by their own details.

  Interim, no code change: a denial per asset the ethermostat must not touch,
  `beekeeper/BathroomLight` and `beekeeper/lumi_remote_b28ac1` today. This is a
  blacklist, and a light paired in Phoscon later is allowed until someone adds
  a denial for it.

  The fix: let a rule select assets by their registered details, for example
  write only to assets whose `DisplayName` ends in `Heater`, or which declare a
  device class the beekeeper would have to start publishing. That makes it a
  whitelist, so a new light is refused by default. It belongs in the paper's
  attribute-coherence section too.

## Correctness

- **A fresh install on one host is refused at the CA.** Reproduced from nothing
  on a second Pi, 22 August. `usecases.setupDefaultConfig` seeds every core
  URL with the host's LAN address, so a maitreD reaching the CA arrives from
  that address, while the CA's own template authorizes maitreD enrollment from
  `127.0.0.1` and `::1` only. Two defaults written by the same framework
  disagree:

      certify: denied maitreD enrollment from "10.0.0.33" (maitreDHosts=[127.0.0.1 ::1])

  With no maitreD nothing can be attested, and the message each system prints
  is about the CA, not about this list. The fix: the CA authorizes its own
  host's addresses by default. It knows them, and a process on the CA's own
  machine is already trusted through loopback, so this grants nothing new.

  (The second defect found that day, the maitreD fetching the whitelist once
  at startup and exiting when the CA was not yet up, went with the maitreD's
  copy of the whitelist: the CA now reads `whitelist.json` per request and the
  maitreD holds none.)

- **A system that exits at the cottage is never restarted.** `Restart=on-failure`
  in `mbaigo-cloud.service` watches `start_systems.sh`, which returns once the
  tmux session exists; the systems inside it are nobody's children. Any
  `log.Fatal` leaves that system down until someone notices, and for the
  meteorologue or the ethermostat that is the heating. One systemd unit per
  system, or a watchdog over the panes. The units now exist
  (`quartermaster/systemd/mbaigo@.service`, `Restart=on-failure`); what is left
  is moving the cottage onto them, after the lab bench (see *Releases*).
- **The systems README lists `parallax4`**, four PWM servos, and there is no
  such directory. Write it or remove the row.
- **The power-cut path has never been tested end to end.** The meteorologue
  now waits for Netatmo and the ethermostat builds controllers without
  thermometers (27 September 2026), but only in unit tests. The real test:
  power off the Pi *and* the router, bring the Pi back first, and check the
  plugs come on within `frostGuardMinutes` plus the start time.

- **`thermostat`'s `controller_2` asks for a temperature and a rotation that
  nothing provides**, on the testbed. Every control cycle logs a failure for it.
  Either give it providers or remove it from the configuration.
- **`kgrapher` and `painter` declare no `localcloud`.** Beyond the painter's
  title, this is why the kgrapher once refused to assemble: it needs at least
  one system to say which cloud it is in.

- **A system's name is its certificate common name, and policy matching is
  exact.** `collector` was the one capitalised system, so the authorizer
  README's own worked example — `"subject": "collector"` — was a rule that could
  never have matched it. Renamed, and a test now pins that a capitalised subject
  does not match a lowercase rule. Worth a check at startup: a system whose name
  differs from its configuration's `systemname` in case alone is a policy that
  silently does nothing.

- **The Asset Interfaces Description has been read by FA³ST, not by a consumer.**
  FA³ST 1.3.0 accepts all four submodels and returns the interface description
  intact, four levels deep, so the shape is right. What that does not show is
  whether the semantics are useful: nothing has yet taken `observable`, `unit`
  and `valueSemantics` out of a shell and done something with them. The AASX
  Package Explorer has still not opened one, and its view is the one an auditor
  would use.

- **A system that loses its `systemconfig.json` silently stops enforcing.**
  Found on AlphaCloud: ds18b20 was running correctly from a configuration whose
  file had been deleted. A restart would have regenerated a template — and a
  generated template carries the authorizer slot empty, which means absent, so
  the system would have come back up serving without checking a token and said
  nothing about it. The reconstructed file is in place, but the hazard is
  general and it fails open. A provider holding a CA-signed certificate has
  evidence it once belonged to a cloud that had a CA; coming up with no
  authorizer configured is at least worth a line in the log, and possibly worth
  refusing until an operator says otherwise.

- **A permission cannot be withdrawn from a system that is using it.** Removing
  a rule from `policies.json` takes effect on the next decision, but a consumer
  holding a token keeps working until it expires — five minutes for an actuation
  on AlphaCloud. That is the same mechanism that lets a cell survive the
  authorizer being down, so it is a trade rather than a defect, but there is no
  way at present to say "stop now". A revocation list checked at the provider
  would be the obvious answer and is not written.

- **meteorologue: what is left of the frozen readings.** On 25 August 2026 the
  cottage's temperatures flatlined for hours while the pane logged success:
  Netatmo signals an expired token with 403, which was not treated as expiry,
  and the error envelope unmarshaled into an empty station list that was then
  logged as a refresh. Both are fixed: 401 and 403 both refresh, and a reply
  with no station data is logged as such. A reading older than `staleAfter`
  (30 minutes) is logged as a warning and still served, deliberately:
  withholding a temperature is the frost guard's decision, not the poller's.
  `tokens.json` is ignored by git through `*.json`.

  Open: **refresh-token rotation.** Netatmo rotates and invalidates both tokens
  on every refresh. A failed `saveTokenFile` is still only a warning, leaving a
  live token in memory and a dead one on disk, so the next restart has nothing
  that works and the recovery is a browser on a headless Pi. Fail the refresh
  when the file write fails. Not rechecked since August: whether a startup
  refresh can race a second process on the same `tokens.json`, and whether the
  refresh is serialized under the mutex with a double-check.

- **An admin host should be authorized less.** Decided 25 August 2026: a Mac
  or Windows host, whose maitreD attests a path rather than the running image,
  gets its own subject in `policies.json` with read-only rights and no
  actuation. A weaker attestation domain is authorized less, not refused. The
  governing principle is that a controller must be present when nobody is,
  and reachable at the same address tomorrow, which a laptop is not. Nobody
  has written that policy entry yet.
- **Windows systems survive a reboot only through a scheduled task.** The
  Windows test of 31 August used `schtasks`; a Windows service is the tidy end
  state. Not yet tested: a different-user process being refused on Windows,
  which is reasoned, not measured.

- **`/doc` is still anonymous on every plaintext port, and now load-bearing.**
  Trimmed on 30 August so it names only the address the request arrived on
  rather than enumerating every address of the host — a Pi running Docker was
  publishing `172.17.0.1`, `172.18.0.1` and `172.19.0.1` to anyone on the LAN,
  which told a reader nothing they could use and an attacker that the host runs
  containers.

  What it still hands out: every system's name and description, each asset's
  `FunctionalLocation`, every service with its forms, units and **methods** — so
  which services accept a PUT — and the bound ports. The data itself is safe: a
  value over plaintext answers 401. This is a map of the plant marked with what
  can be written to, not access to it.

  **Do not close it before the replacement exists.** Over https it already sits
  behind `RequireAndVerifyClientCert`, so a browser cannot read it there at all —
  plaintext is the only way a person sees it. Closing it now would take away the
  only view of a system that has *not yet joined the cloud*, which is precisely
  when a deployer needs one, and the canvas cannot help there because the canvas
  is built from the graph.

  The order is: (1) teach the envoy proxy to serve `/doc` — it already holds a
  `core`/`syslist` policy, so it can enumerate; (2) make `docs.go` emit
  **relative** links, because it builds them absolutely from `IPAddresses[0]` and
  a proxied page would send every click back to the plaintext port — a fix worth
  making anyway, since that URL is already wrong behind NAT or on a multi-homed
  host; (3) then replace the plaintext page with a minimal self-status: identity,
  enrollment state, what it is retrying. Not the cloud's structure.

- **System-level mobility is not derived.** Agreed 30 August: an asset declares
  what constrains it, and a system's mobility is the most restrictive of its
  assets — fixed if any is fixed, tethered if any is tethered (union of tethers),
  movable only if all are. The asset half is done; the system half is not, so
  anything reading the graph has to fold over the assets and get the rule right
  independently. It should never be declarable on the system: a hand-written
  value can contradict its assets, and it goes stale silently the first time an
  asset with a GPIO pin is added to a system marked movable.

## Releases and deployment

- **The release key is not made yet.** Decided 13 December 2026: it lives on a
  USB stick, so that signing a release needs a person and the stick as well as
  write access to the LTU server. Make it on the stick
  (`cd quartermaster && go run . -keygen /Volumes/<stick>/release-ed25519.pem`),
  keep a second copy on another stick kept elsewhere, and make the stick's path
  `RELEASE_KEY`'s default in the Makefile. Until then no quartermaster installs
  anything: it needs both `manifestURL` and `publicKey`.
- **No host runs on the systemd units yet.** First the lab Pi 4: disable
  `mbaigo-cloud.service`, install the user units, `enable-linger`, enable one
  instance per system. That is also the first real run of the quartermaster's
  self-update and of `mbaigo-rollback@.service`. The cottage only after both
  have worked on the bench.
- **The quartermaster does not order updates across hosts.** Each host updates
  on its own timer, so a lead registrar can be updated before its standby. The
  election hands over within a second, which has been tolerable, but the order
  the rollout is meant to have is not guaranteed.
- **A CA run as its own user is out of the quartermaster's reach.** It is in
  another user's systemd manager, so it is updated by hand, as DEPLOYMENT.md's
  recommended one-host layout has it.
- **The lab Pi 4 (192.168.1.5) is still to be redeployed**: esr, orchestrator
  and uaclient (the Siemens PLC at 192.168.1.111), in unsecured mode, as a
  cloud of its own. Waiting for the cloud's name; it must not be `cpslab`, or
  its registrar joins the election with the Pi 3 and the Pi 5.
- **The lab Pis churn on DHCP.** Static addresses for the Pi 4 (.5), the Pi 3
  (.6) and the Pi 5 (.16) before anything is automated against them.
- **The modeler does not push to SysView yet on the laptop**: `sysViewURL` is
  unset there, and port 8686 has to be open on the Mac.

## Loose ends in the systems

- **The helm is duplicated** in `loader` and `parallax360`: one pilot, a
  priority list, stop by anyone, silence is a stop. It belongs in mbaigo, once,
  before a third vehicle copies it again.
- **`Metres` in JSON keys** of the gamer, loader and cartographer, against the
  US spelling everything else uses (parallax360 says `Meters`). Renaming a key
  breaks every deployed `systemconfig.json`, so read both for one release.
- **spiker**: magnetometer calibration (hard and soft iron); a continuous gyro
  zero rather than one at startup; recovering when the chip resets; reading
  the FIFO rather than polling; SysML units for m/s², rad/s and µT.
- **cartographer**: heading from the spiker's gyroscope rather than from the
  difference of the wheels, and wheel steps gated out when they disagree with
  it, which is what slip looks like.
- **`afo-lis.ttl` uses a range class it does not declare.**
- **modboss streams every poll of a binary input until mbaigo is tagged.**
  `SignalB_v1a.DistanceFrom` is on mbaigo's dev branch; with v0.4.4 a coil or
  discrete input is sent to its subscribers on every poll, twenty times a
  second. Tag mbaigo and bump modboss's pin.
- **A light beam shorter than modboss's poll period can be missed.** If parts
  must be counted, the WAGO program should latch or count the interruption and
  modboss stream the count.

## Vocabulary

### The form's type name and its wire version are different strings

A service advertises `"Forms": ["SignalA_v1a"]` in its details, but the payload
must carry `"version": "SignalA_v1.0"`. The first is the Go type, the second is
the key in `FormTypeMap`. Anyone writing a client by reading the service
registry gets it wrong, and it cost the Artitrax team an afternoon on 8
September 2026.

The mismatch is now in five forms, not two: `ScanA`, `PoseA` and `MapA` follow
the same convention.

Options, none of them taken yet:

- have `Unpack` accept the type name as an alias for the version — forgiving,
  but it makes two spellings correct forever;
- advertise the wire version in `Forms` — honest, but it changes what the
  kgrapher emits and what `alc:` carries, so it is a graph-visible change;
- leave it and document it, which is what the loader README now does.

The middle option is probably right and is exactly the kind of breaking change
the release pause exists to batch.

- **The painter shows no core systems on the cottage's canvas.** Fixed in the
  code and deliberately not deployed: the cloud was left running on 6 September
  rather than take a fifth restart in a day. The cause is worth keeping even
  though the fix is done, because it caught two consumers and only one of them
  was noticed. Written as `a afo:System, afo:CertificateAuthority` — valid
  Turtle — the core systems stopped being systems to both hand-rolled parsers
  in this project, which read a line at a time and made the object the whole
  string. The kgrapher stopped counting them and the painter stopped drawing
  them, and neither said anything, because a parser that does not know a
  construct does not complain about it. The emitter repeats the predicate now.
  The next deployment carries it.

- **`alc:hasType` and `alc:hasDatabase` are declared and never read.** That is
  not on its own a reason to remove them, and the reasoning that removed
  `hasPKI` does not apply: X.509 was the only value the framework could state,
  where `Database: InfluxDB` is contingent and `Type: Interactive` genuinely
  separates the four systems a person opens in a browser from the twenty that
  only talk to machines. Both are true and non-obvious facts about a
  deployment, and a graph exists to be asked questions its author did not
  anticipate — Triona is about to be exactly that reader. So decide what each
  means rather than delete it: `Type: Interactive` is close to something AFO
  could say properly, beside `Mission`; and `Database: InfluxDB` is a
  *dependency on a service outside the cloud*, which the vocabulary cannot
  express at all and which an FMEA plainly wants — every measurement the
  collector writes ends somewhere the cloud does not control.

  Two others were checked at the same time and must stay: `ModuleName` is read
  three times by the ethermostat and is what pairs a heater with its room's
  sensor, and `Format` is how the envoy knows what it has captured. Neither is
  decoration, and the check that established it was made only after nearly
  recommending their removal.

- **mAF and AFO describe the same framework and have drifted.** Partly
  closed 27 September 2026: ports now carry units (ISQ/SI types and
  measurement references, plus the QUDT identifiers the graph uses, mapped in
  `mbaigo/usecases/sysml_units.go`), missions are a closed enumeration, the
  authorizer and maitreD have types, and unit assets have a functional
  location. `modeler/maf_test.go` fails if the missions, the units mAF must
  declare or the core systems drift again. Not yet loaded in a SysML v2 tool;
  `MAF_SAMPLE=<file> go test -run CarriesUnits` in the modeler writes a model
  to check.

  Closed the same day: `modeler/mAF.sysml` is now generated (`go generate`,
  `cmd/mafgen`) from `kgrapher/ontologies/afo.ttl`, `afo-maf-mapping.tsv` and
  `maf-frame.sysml`, and a test fails if it is not what the generator makes
  of them. Every one of AFO's 78 terms has a row: 47 generated into mAF
  (including the security posture, endpoints, external attachments, Mode and
  the service port's methods, forms, mode, registration period and
  subscribability, which the model generator now fills from the same
  functions the graph is written from), 15 written by the model generator,
  16 deliberately not modeled. Still to do: load a generated model in a
  SysML v2 tool (`MAF_SAMPLE=<file> go test -run CarriesUnits` writes one),
  and decide whether
  FunctionalLocation becomes a part. `kgrapher/files/afo.ttl` (AFO 1.0.0) and
  `modeler/afo.sysml` (its April hand translation) are read by nothing.

## Not yet run on hardware

The mission type, `ServicePointList_v1`, the cervice lock, the client transport
and the whole subscription mechanism are committed and tested, and only the last
has been near a Raspberry Pi. The staged-upgrade path for the discovery form —
an old orchestrator with a new consumer — is covered by unit tests and has never
been run as a mixed cloud.

The quartermaster (install, verify, roll back, update itself) is tested against
a fake systemd only. parallax360 has not driven a wheel: the feedback decoding,
the PWM through sysfs on the RP1 and the control loop's gains are from the
datasheet and a simulated robot.

modboss's shared, reconnecting connection and its poller are tested against a
fake Modbus server only, not yet against the WAGO.
