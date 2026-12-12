# Label modes

Container labels decide what bulwark manages. Three labels and one config key
shape that. Like every `bulwark.*` label they only count when you set them on
the container (compose `labels:` or `docker run --label`); a label an image
publisher baked in is ignored.

## Opt-in mode

```yaml
label_mode: opt-in   # default: opt-out
```

In `opt-out` mode (the default) bulwark manages every container except those
labelled `bulwark.enable: "false"`. In `opt-in` mode bulwark manages only
containers labelled `bulwark.enable: "true"`; every other container is ignored
(no scan, no notification). An unparseable value, an image-baked
`bulwark.enable: "true"`, or an image that cannot be inspected never opts a
container in. Any other `label_mode` value is a startup error.

## Monitor-only

```yaml
labels:
  bulwark.monitor-only: "true"
```

The container is scanned and notified about like any other, with the
rationale prefixed `MONITOR-ONLY`, but bulwark never applies an update to it,
not even an approved one and not in dry-run. An invalid value holds the
container. A `bulwark.monitor-only` baked into the image is ignored and holds
the container from auto-apply; to monitor it, set the label on the container
with a different spelling of the same value (for example `"yes"` for a baked
`"true"`).

## Depends-on

```yaml
labels:
  bulwark.depends-on: "db,cache"
```

Comma-separated names that must be applied before this container. Names match
compose service names or container names within the same compose project;
standalone containers (no compose project) match container names among other
standalone containers. This adds to compose's own `depends_on`. It only orders
applies: a failed dependency does not skip standalone dependents (compose
projects keep their existing rule that a failure skips the rest of the
project). Unknown names are ignored; cycles are tolerated with a warning. Names
may use letters, digits, `_`, `.` and `-`, at most 32 per label.
