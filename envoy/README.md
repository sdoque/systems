# mbaigo System: envoy

**Status: running against the cottage cloud.**

The envoy fetches the cloud's own descriptions on behalf of a person.

```bash
envoy cloudgraph cloudmodel
envoy -dir ~/captures cloudgraph
```

---

## The problem: a cloud with no place for its owner

The subject of every authorization decision is the Common Name of a **verified
client certificate**, and the CA issues one only to a binary whose SHA-256 the
maitreD finds on the whitelist. A browser cannot attest. Neither can `curl`, nor
a person at a laptop.

So the moment a local cloud adopts authorization, its owner is locked out of
reading it:

```
$ curl http://192.168.1.109:20105/kgrapher/assembler/cloudgraph
the caller presented no verified certificate
```

That is the correct answer to the request as asked. It is also an unusable
situation: the one person responsible for the cloud cannot see what it thinks it
is.

## Two tempting answers, both wrong

**Declare the services core-mission.** Core services are exempt from the token
check so the cloud can bootstrap, and marking `cloudgraph` core would open it
immediately. But `core` is a claim the [authorizer](../authorizer/POLICY.md)
reasons about, and the [assessor](../assessor/README.md) reads the same
vocabulary to decide what a failure costs. Lying to the taxonomy to gain access
corrupts it for everything that depends on it.

**Issue a certificate to a person by hand.** The CA would have to skip
attestation for that one CSR — and attestation is what the whole trust chain
rests on. A single manual exception is indistinguishable, afterwards, from a
compromise.

## The third answer

A binary that enrolls the ordinary way. It is whitelisted like any other system,
named in `policies.json` like any other subject, and can be refused like any
other. **Access is delegated rather than granted**, which is what an envoy is —
and it means the operator's reach is written down in the same file as everything
else, where it can be audited and revoked.

The operator reads what the envoy wrote to disk. Nobody is let into the cloud.

---

## What it does

For each service definition named on the command line it discovers **every**
provider through the orchestrator, reads each one with the access token the
orchestrator issues, and writes the body to its own file.

**Bodies are never parsed.** A Turtle graph and a SysML v2 document are not
forms the framework knows how to unpack, and a capture tool that could only save
what it could also interpret would be useless for exactly the documents worth
saving. What the provider sent is what lands on disk.

Files are named `system-asset-service-<timestamp>.<ext>`, so a directory of
captures can be read without opening any of them. The extension prefers the
`Format` the provider registered — a person wrote "Turtle" there — over the
Content-Type, which is often just `text/plain`.

| Flag | Meaning |
|---|---|
| `-dir` | where to write (default `.`) |
| `-wait` | how long to wait for enrollment (default 90s) |
| `-timestamp=false` | overwrite rather than accumulate |
| `-serve` | stay up and serve the named services to a browser on this host, instead of writing files |
| `-port` | the loopback port to serve on with `-serve` (default 8190) |

Nothing captured exits non-zero: a script that treats an empty capture as a
success archives nothing and says nothing.

## Serving a browser: `-serve`

```
envoy -serve view cloudpicture
```

The capture answers "what did the cloud look like at 16:29"; `-serve` answers
"show me the cloud now, and let me click on it". The envoy stays up, holds the
discovered providers and their tokens, and hands each read to a browser at
`http://127.0.0.1:8190/`. Each service is published under the last segment of
the provider's own path, so the painter's canvas, which fetches its data with
the relative URL `model`, works unmodified, and the browser never learns the
cloud's addresses.

It is a resident system in this shape, started like any other (a `systems.txt`
line, or a systemd drop-in that adds the arguments; see the quartermaster's
README). It waits for its certificate as long as it takes, rather than giving
up after `-wait`, and keeps asking for a service nobody provides yet.

Deliberately narrow:

- **Loopback only.** A delegated credential reachable from the network is not
  a viewer but a way into the cloud for whoever finds the port. Use
  `ssh -L 8190:127.0.0.1:8190 <host>` to look from another machine.
- **The `Host` header must name this machine**, which closes DNS rebinding: a
  site the operator visits cannot make their browser the attacker's client.
- **GET only**, and discovery with the `read` action only. Nothing is
  forwarded that could actuate. Serving the beehive, which actuates, is a
  separate decision that has not been taken.
- **One binary with two modes**, not two binaries, because the whitelist keys
  on a hash and two would be two entries to keep in step.

---

## It must run on the host it enrolls from

Attestation works by the CA asking the maitreD **on the requester's own host**
to measure the process behind the request. So the envoy runs on a host that has
a maitreD the CA accepts: a Pi of the cloud, with the files collected over
`scp`, or a Mac or Windows machine running its own maitreD, listed in the CA's
`maitreDHosts` (see DEPLOYMENT.md, *A Mac* and *A Windows host*). A laptop with
no maitreD cannot run it, by design: that is the same property that stops
anyone else running it from theirs.

## Deliberately not registered

Every other system here registers what it provides. This one provides nothing
to the cloud: it is a person's hand reaching in. A capture runs for a few
seconds, and a service registered by a process about to exit is a stale record
somebody will try to consume. With `-serve` it stays up, but what it serves is
for a browser on the loopback interface, not for other systems, so it still
registers nothing.

That is safe only because **no rule naming this subject may use
`must_match_attribute`**. The authorizer resolves a subject's attributes from
its registry entry; with no entry there are no attributes, and such a rule would
refuse everything. The envoy's rules are unpaired for exactly this reason.

## Read-only, and that is the point

Its policy grants `read` on the observable missions and nothing else. A
delegated tool that could also write would be a way to drive the heating from a
laptop that holds no certificate — the very thing authorization exists to
prevent. `TestCottageDecisions` asserts it: the envoy may read a temperature and
may not switch a plug.

To widen what it may read, add a mission to its rule in `policies.json`. To
revoke it entirely, delete the rule — or take its hash off the whitelist, and it
cannot even enroll.

---

## Running the tests

```bash
go test ./...
```

| Test | What it checks |
|---|---|
| `TestACaptureIsNamedAfterWhereItCameFrom` | System, asset and service in the filename |
| `TestATimestampIsAddedWhenAsked` | And that two captures do not overwrite each other |
| `TestTheRegisteredFormatBeatsTheContentType` | The considered answer wins |
| `TestAProviderCannotChooseWhereThisWrites` | A hostile service definition cannot escape the capture directory |
| `TestAnUnparsableURLStillProducesAName` | An odd URL does not drop a capture |
| `TestTheTemplateDeclaresAMission` | A subject the authorizer can classify |
