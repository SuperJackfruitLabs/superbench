---
title: The live terminal
description: A read-only mirror of what a bench's writer is doing, shown in SuperBench web's Terminal tab and through bench attach. What is mirrored, who sees it, and its limits.
status: wet paint
---

`benchd` keeps a **terminal mirror** for each bench: a copy of the output the holder of its lease is
producing, kept so that people with access can watch. It is read-only. There is no path from a
watcher's keyboard to the bench.

## What is mirrored

- **Writer SSH sessions.** A shell with a PTY is copied as it is. Each exec session starts with a
  header line, `── <command name> ──`.
- **Supervised runs.** The output of a run `benchd` supervises.
- **Lease changes.** When the lease changes hands the mirror gets `── lease: <holder> ──`.

The mirror keeps the newest 256 KiB for each bench, in memory. A restart of `benchd` empties it.
Nothing is copied while nobody watches.

Not mirrored: a run started on the host by hand with the `bench` CLI, and SFTP. SFTP is not a write
and does not count as one. For output the mirror did not see, read the saved output under Logs.

## The Now panel

Two values in a bench's `now` observation are measured:

- `last_write`: when the latest input byte arrived on a writer session. After a `benchd` restart it
  is unknown until the next input.
- `terminal_live`: true while a writer session is open or a mirrored run is going.

## Watching in the browser

The Terminal tab of a bench in [SuperBench web](/reference/bench-web/) draws the mirror in a
read-only terminal. "Pause scrolling" holds the view while you read; output that arrives meanwhile
is kept (up to 1 MiB) and shown when you resume. The line under the terminal says how many people
watch and who: "2 watching: a, b".

If the host cannot serve the stream, the tab says so: "The live terminal is not available on this
host yet. Saved output is under Logs." Other end messages say that your access ended, that the
bench is gone, that you are signed out, or that the host has too many live terminals.

## Watching from your machine

[`bench attach`](/reference/bench/#bench-attach) runs `ssh` against the host's door on the
`superbench-attach` subsystem and prints the same mirror in your own terminal. It is watch-only:
the host discards anything you type. Leave with Ctrl-C. If you fall behind the output, the host ends
the session with `superbench: you fell behind; attach again`.

## Who sees it

Anyone who can already watch a bench sees its live terminal output. That means remote watchers are
on and a grant covers the bench. There is no separate switch. Output can include anything a writer
prints, so grant read access with that in mind. See the
[security model](/start/security-model/).

Everyone who can see the bench also sees who is watching: web viewers who streamed within the last
15 seconds, and `bench attach` sessions.

## Limits

| What | Bound |
| --- | --- |
| Mirror per bench | 256 KiB, newest kept |
| Held stream calls per `benchd` | 8; the ninth is refused `busy`. Checks that do not wait never count. |
| Longest hold of one stream call | 8 seconds (`wait_ms`) |
| Live benches the web front streams per host | 8 |
| Watcher sessions per bench | 8; `bench attach` sessions count against it |
| Re-check of each viewer's own access | every 10 seconds; a viewer whose last good check is older than 12 seconds gets nothing more, and its stream closes so the browser reconnects and is checked again |
| Keep-alive to the browser | every 20 seconds |

The web front runs one poller for each watched bench and fans its output out to the viewers. A
viewer whose grant is removed stops receiving output within about 12 seconds; the others on the
same bench are not affected.
