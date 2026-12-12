# quartermaster

The quartermaster keeps a host's systems at the release its cloud follows. One
runs on every host. It:

1. reads a signed manifest from the release server;
2. downloads the binaries that changed;
3. installs them in a fixed order, restarting each system;
4. checks that each one comes back certified, and puts the previous binary back
   if it does not;
5. reports what the host runs.

It takes no instructions over the network. It pulls, and it reports. Nothing
in the cloud can make it install anything: only a manifest signed with the
release key, which is kept offline, can.

## Who decides what

The quartermaster installs. It does not judge:

| who | does what |
|---|---|
| build machine | builds the binaries, the whitelist and the manifest from the same files, and signs the manifest |
| quartermaster | believes a manifest only if its signature holds, installs a binary only if its hash is the manifest's |
| maitreD | measures what a restarted system actually runs |
| CA | certifies it only if that hash is on its whitelist |

So a binary that reaches a host but not the whitelist is installed, gets no
certificate, fails the check, and is rolled back. A host can never run, for
long, a version the CA does not certify.

The manifest is signed with an Ed25519 key of its own, not by the cloud's CA.
The CA is an online system, and a key that approves installs belongs offline.

## What a check does

Every `checkMinutes` (an hour, varied by a tenth per host so that a cloud's
hosts do not restart together; the first check two minutes after starting):

1. **Read** `manifestURL` and `manifestURL.sig`, and verify the signature
   before reading anything in the manifest.
2. **Refuse** a manifest issued before the one installed. A properly signed
   old release cannot be replayed to take a host back to it.
3. **Plan.** It looks only at the systems this host runs: the enabled
   instances of `mbaigo@.service`. A system whose binary already hashes to the
   manifest's is left alone.
4. **Download** every binary of the plan, checking size and SHA-256, before
   anything is replaced. A network that fails halfway leaves the host as it
   was, and the next check tries again.
5. **Install**, one system at a time, in this order:
   - the application systems;
   - `esr`, `orchestrator`, `authorizer`;
   - `ca`;
   - `maitreD`, because every other system's re-enrollment needs it;
   - itself, last.

   For each system it:
   - keeps the running binary as `<system>_rpi64.previous`;
   - moves the new one into place;
   - restarts the unit.
6. **Verify**, within `verifySeconds`. The system must:
   - **serve.** In a cloud with a CA that means on its HTTPS port, which a
     system binds only once it is certified, so attestation and the whitelist
     are part of the check. In a cloud without a CA it means on its HTTP port,
     which says less;
   - **run the new binary.** Its process's `/proc/<pid>/exe` must hash to the
     manifest's;
   - **stay up** for `settleSeconds`, as the same process.
7. **Roll back** a system that fails: put `.previous` back, restart it, and
   stop the rollout there. Systems already updated stay updated, since each
   passed its own check. The failed release is not tried again, because a
   binary that did not come up will not come up next hour either. A newer
   manifest is.

### Updating itself

The quartermaster is last in every rollout:

1. It swaps its own binary.
2. It writes down that it is doing so.
3. It asks systemd to restart it.

The new process finds the note on starting. Within `verifySeconds` it must come
up on its own port:

- **If it does**, it deletes `.previous` and records the release.
- **If it doesn't**, it puts `.previous` back and exits, and systemd starts the
  old one, which records the failure.
- **If the new binary will not even start**, systemd gives up after five tries
  and runs `mbaigo-rollback@quartermaster.service`, which restores the previous
  binary and starts it.

## The services

| service | method | form | what |
|---|---|---|---|
| `installation` | GET | `Installation_v1` | the release installed, the last check's state and reason, and each system's binary hash, with whether it is the manifest's |

The state is one of the following:

| state | meaning |
|---|---|
| `current` | the host is on the latest release |
| `installing` | a rollout is under way |
| `restarting` | restarting into a new quartermaster |
| `failed` | a system was rolled back; the reason names it |
| `refused` | the manifest was read and not believed: a bad signature, a malformed list, or an older release |
| `unreachable` | the release server could not be read, or a download failed |
| `unconfigured` | there is no manifest URL or public key |
| `unchecked` | it has just started |

The service's mission is *measurement*, not *core*, so it is served behind the
authorizer. Which version runs on which host is reconnaissance.

`Installation_v1` is defined in this system, not in mbaigo's forms, because
nothing consumes it yet. It moves to mbaigo when something does, such as a
kgrapher or modeler that shows versions across the cloud.

## Setting up

### On the build machine, once

Make the release key and note the public key it prints:

```
cd quartermaster && go run . -keygen ~/.mbaigo/release-ed25519.pem
```

Keep the key off every host and out of the repository. `-keygen` refuses to
overwrite an existing key: a new key strands every host configured with the
old one.

### For each release

```
make release VERSION=0.4.5
make manifest VERSION=0.4.5
```

`make manifest` signs `rpiExec/manifest.json`, listing every staged `_rpi64`
binary with its hash and size; `RELEASE_KEY=` points it at another key file.
Publish `manifest.json` and `manifest.json.sig` with the binaries. Each binary's
path in the manifest is relative to the manifest, so the binaries are fetched
from wherever the manifest is.

**One manifest per cloud**, so that a release reaches the lab bench before the
cottage. Publish each release in a folder of its own, and sign one manifest per
cloud beside the folders:

```
rpiExec/0.4.5/<system>/<system>_rpi64
rpiExec/lab.json      lab.json.sig       signed with -prefix 0.4.5/ when 0.4.5 is built
rpiExec/cottage.json  cottage.json.sig   signed with -prefix 0.4.5/ once it has run in the lab
```

```
cd quartermaster && go run . -sign -key ~/.mbaigo/release-ed25519.pem \
    -root ~/go/src/github.com/sdoque/rpiExec -release 0.4.5 -prefix 0.4.5/ \
    -out ~/go/src/github.com/sdoque/rpiExec/cottage.json
```

Each host's `manifestURL` names its cloud's manifest.

### On each host, once

The systems run as systemd **user** units, one per system, in the manager of
the user that runs them all. The maitreD attests only its own user's processes,
so they must share a user. Restarting them then needs no privilege that user
does not already have.

1. Stop the tmux cloud and disable its unit, or every system runs twice:

   ```
   sudo systemctl disable --now mbaigo-cloud.service
   ```

2. Install the units from [systemd/](systemd/):

   ```
   mkdir -p ~/.config/systemd/user
   cp -r systemd/mbaigo@.service systemd/mbaigo-rollback@.service \
         systemd/mbaigo@quartermaster.service.d ~/.config/systemd/user/
   systemctl --user daemon-reload
   ```

3. Let the user's manager run without anyone logged in, so the systems start
   at boot. This is the step that needs a password:

   ```
   sudo loginctl enable-linger $USER
   ```

4. Enable what the host runs. The instance name is the system's folder in
   `~/rpiExec`:

   ```
   systemctl --user enable --now mbaigo@maitreD mbaigo@esr mbaigo@quartermaster mbaigo@thermostat
   ```

   A system that needs arguments, such as `envoy`, gets a drop-in
   `~/.config/systemd/user/mbaigo@envoy.service.d/args.conf`:

   ```
   [Service]
   ExecStart=
   ExecStart=%h/rpiExec/envoy/envoy_rpi64 -serve view cloudpicture
   ```

5. Configure the quartermaster: set `manifestURL` and `publicKey` in its
   `systemconfig.json` (see below) and restart it:

   ```
   systemctl --user restart mbaigo@quartermaster
   ```

Logs are in the journal: `journalctl --user -u mbaigo@esr -f`.

The unit restarts a system that exits with an error, which the tmux session
never did. It stops restarting after five failures in two minutes: a
configuration error does not fix itself.

Adding a system to a host is still a person's job. Copy its binary, let it
write its configuration, edit it, and enable its unit. The quartermaster
installs only systems already there and enabled.

## Configuration

| trait | default | meaning |
|---|---|---|
| `manifestURL` | (empty) | the signed manifest this host follows; its signature is the same URL with `.sig`. Empty: install nothing |
| `publicKey` | (empty) | the release key's public half, in base64, as `-keygen` prints it |
| `systemsDir` | `..` | the folder holding one folder per system, relative to the quartermaster's own |
| `suffix` | `_rpi64` | this platform's binary suffix |
| `checkMinutes` | 60 | how often the manifest is read |
| `verifySeconds` | 180 | how long a restarted system has to be certified and serving |
| `settleSeconds` | 10 | how long it must then stay up |

Its state is kept in `quartermaster.state.json` beside its configuration:

- the release installed;
- a failed release not to retry;
- a self-update in progress.

Deleting the file makes it retry a failed release. It also lets an older
release be installed again.

## Not yet done

- **No coordination across hosts.** Each host updates on its own, so a lead
  registrar can be updated before its standby. The election hands over within
  a second, so this has been tolerable, but the order is not guaranteed.
- **Linux and systemd only.** A Windows or Mac host is updated by hand.
- **A CA run as its own user**, as DEPLOYMENT.md recommends, is in another
  user's manager. That user's quartermaster cannot reach it, so it is updated
  by hand.
- **Old versions are not retired.** A system certified on an old binary keeps
  its certificate for its lifetime. Removing a hash from the whitelist stops
  new certificates only.
- **Rollback does not undo configuration.** A release whose systems need a
  configuration change is still a person's job.

## Compiling

```
make quartermaster                 # from systems/: the Pi binary into rpiExec/
GOOS=linux GOARCH=arm64 go build -o quartermaster_rpi64
```

It refuses to run anywhere but Linux. `-keygen` and `-sign` work everywhere.
