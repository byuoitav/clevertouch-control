# clevertouch-control

CleverTouch display control using RS-232 commands through a TCP-to-RS-232
adapter on port **4999**. The HTTP service defaults to port 8013. The panel's
native IP port listed in the supplied documentation is not used; power-on
requires the serial connection.

## Startup and feedback

Like `adcp-control`, the service serializes commands per display and retains
the latest requested input, volume, mute, and blank setting while the display
is starting or unavailable for those commands. Existing setter endpoints still
return HTTP 200 with `1` when a request is accepted, including deferred requests.
Acceptance does not confirm that the panel has applied the setting.

After a power-on request, power feedback reports `on` during startup. Input,
volume, and mute reads return the queued value, then the last known value when
available, instead of sending those queries during startup or while commands
are pending. Before any value is known, synthetic defaults are `hdmi1`, volume
`0`, and mute `false`. Standby reads use the same synthetic settings. Normal
hardware feedback resumes once power is on and deferred commands are applied.
`/api/v1/:address/booted` retains `System Off` during tracked startup and reports
`System On` after it finishes; this is not an Android boot-complete diagnostic.

A background worker checks actual power every two seconds while work is pending.
Once the serial power response indicates on (including backlight-off), it
applies input, volume, mute, and blank in that order. A rejected command stays
queued and is retried on the next probe; repeated requests replace older values
for that setting. The protocol has no distinct startup-ready response, so set
acknowledgments determine whether deferred commands succeeded.

If power remains in standby, a pending power-on is retried at most three times,
at least 15 seconds apart. All startup/deferred work expires after five minutes;
duplicate requests do not extend that deadline. Expiry clears synthetic state
and pending commands and logs the failure. Power-off cancels pending startup
and settings, even if the power-off command itself fails. Deferred work is
in memory and does not survive a service restart.

Commands use the documented `401+` success and `401-` failure replies. Malformed
responses are errors. TCP connection and I/O deadlines are three seconds each.
Backlight-off (`000`) is treated as powered on, not standby (`002`).

## Validation

Run `go test -p 1 ./...` to test the service with one build worker. The action
tests simulate serial replies, startup rejection and recovery, command
replacement, independent displays, cancellation, retry limits, concurrent
requests, and automatic replay. Verify timing with a physical panel and adapter
before deployment.
