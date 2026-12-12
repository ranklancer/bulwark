# Trust-label provenance

Some `bulwark.*` labels grant something. These are the **trust labels**:

| Label | What it grants |
| --- | --- |
| `bulwark.verify.break-glass`, `bulwark.verify.break-glass-expires` | Passing a block-mode verify gate |
| `bulwark.hook.pre-update`, `bulwark.hook.post-update`, `bulwark.hook.rollback` | Running a script as bulwark |
| `bulwark.snapshot.dataset`, `bulwark.snapshot.auto` | Choosing what bulwark snapshots and restores |
| `bulwark.enable` | Opting a container in or out |

`bulwark.risk` (it can only raise risk) and `bulwark.health.timeout` are not
trust labels.

## Why a record

Nothing on a container shows who set its labels. Docker copies an image's own
`LABEL`s onto every container made from it, and tools that recreate
containers (an older bulwark, Watchtower, Portainer's "recreate") copy the old
container's labels, including ones an earlier image supplied, onto the new
one. bulwark already ignores a label whose value matches the image the
container runs now ([verify-gate.md](verify-gate.md), section 5), but a label
inherited from an **earlier** image no longer matches anything and would look
operator-set.

So the proof lives outside the container. You record each trust label in
bulwark's config store (`<data-dir>/config.enc`, encrypted and authenticated
with `<data-dir>/config.key`), and bulwark honours a trust label only while the
container's value matches your record exactly. An image cannot write the
record.

- A trust label that is not recorded, or whose value differs from the record,
  is ignored. Its container is still scanned and notified about, but it is
  held from auto-apply, with a reason naming the label, until you record or
  remove the label. The one exception is `bulwark.enable: "true"`, which
  grants nothing in the default opt-out mode and is ignored without a hold.
- A record grants nothing by itself. If the label is not on the container, the
  record has no effect.
- An empty label value (`""`) grants nothing and needs no record.
- A recorded break-glass still has to be valid at decision time: it expires
  at `bulwark.verify.break-glass-expires`, at most 30 days ahead.

## Recording labels

Set the label in compose as before, check what the container actually carries,
then record it:

```sh
docker inspect --format '{{json .Config.Labels}}' sonarr
bulwark labels trust --data-dir /data sonarr \
  bulwark.hook.pre-update=/hooks/sonarr-backup.sh
```

In the containerised deployment, run it inside the bulwark container:
`docker exec bulwark bulwark labels trust --data-dir /data <container> key=value ...`.

A break-glass is recorded with its expiry in one command (the reason without
an expiry, a past expiry or one more than 30 days ahead is refused):

```sh
bulwark labels trust --data-dir /data sonarr \
  'bulwark.verify.break-glass=vendor image not signed yet' \
  bulwark.verify.break-glass-expires=2026-01-15T00:00:00Z
```

Other subcommands:

```sh
bulwark labels list --data-dir /data            # what is recorded
bulwark labels revoke --data-dir /data sonarr   # drop every record for sonarr
bulwark labels revoke --data-dir /data sonarr bulwark.hook.pre-update
```

Records are kept by container name (as `docker ps` shows it), which Compose
keeps across recreates. Recording and revoking are written to the audit log
(`labels.trusted`, `labels.revoked`). The daemon re-reads the store at the
start of every scan, so a record or revocation takes effect at the next scan
without a restart. If the store cannot be read, that scan honours no trust
label.

## Upgrading from a release without records

Nothing already on your containers is trusted after the upgrade. Every
container that carries a non-empty trust label is held from auto-apply until
you record the label. bulwark does not offer to "trust everything that is
there now", because a label inherited from an earlier image is exactly what
this check exists to catch.

1. Before or after upgrading, list the trust labels in use:

   ```sh
   docker ps -q | xargs docker inspect --format \
     '{{.Name}} {{range $k, $v := .Config.Labels}}{{if or (eq $k "bulwark.enable") (eq $k "bulwark.verify.break-glass") (eq $k "bulwark.verify.break-glass-expires") (eq $k "bulwark.snapshot.dataset") (eq $k "bulwark.snapshot.auto") (eq $k "bulwark.hook.pre-update") (eq $k "bulwark.hook.post-update") (eq $k "bulwark.hook.rollback")}}{{$k}}={{$v}} {{end}}{{end}}'
   ```

2. Compare each with your compose files. Record only the ones you set
   yourself (`bulwark labels trust`). Remove any you did not set: it came from
   an image.
3. The example compose sets `bulwark.enable: "false"` on bulwark itself. Record
   it too (`bulwark labels trust --data-dir /data bulwark bulwark.enable=false`),
   or bulwark is held rather than skipped: it still never updates itself, but
   it appears in scan results and notifications.
4. `bulwark scan` reads the record from `--data-dir`. Without `--data-dir` it
   has no record, so every trust label is ignored and its container held.
