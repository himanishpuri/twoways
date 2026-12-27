<p align="center"><img src="docs/logo.svg" alt="twoways" width="360"></p>

<p align="center"><b>Change a workflow's code while it is paused. See which edits resume safely, which are refused, and which silently charge the customer twice.</b></p>

<p align="center">Go · standard library only · MIT</p>

## The problem

Order checkouts, refunds and bookings often run as **durable workflows**: programs that can stop halfway, for minutes or days, and pick up where they left off. While one is paused, you deploy new code. When it wakes up, the engine has to fit the old progress onto the new code. It does that in one of two ways: **replay** (rerun the new code from the top and feed it the results saved so far) or **snapshot** (restore the saved variables and jump to the same spot). Both can go quietly wrong on an edit that passes every normal test.

<p align="center"><img src="docs/two-ways.svg" alt="A checkout pauses after packing. The new code moves the charge after packing. Replay notices the history no longer fits and refuses. Snapshot jumps to just after packing and charges the card again." width="900"></p>

twoways contains a small durable workflow engine that can recover both ways. It pauses each example workflow at every possible point, deploys each edit, resumes it with five recovery strategies, and judges every run by what reached the outside world.

## What it found

<p align="center"><img src="docs/heatmap.png" alt="Heatmaps for the checkout example: one grid per strategy, rows are edits, columns are pause points, cells are ok, refused, failed or wrong." width="900"></p>

Three example workflows, 13 hand-written edits and 78 generated ones, 10 pause points each, 5 strategies: **4,550 resumed runs**. Each strategy below covers 910 of them. Open [docs/report.html](docs/report.html) in a browser for the full interactive report; the sweep command in [Try it](#try-it) rebuilds it.

| Strategy | ok | refused | failed | wrong |
|---|---:|---:|---:|---:|
| `replay-name` | 488 | 327 | 47 | 48 |
| `replay-args` | 487 | 376 | 38 | 9 |
| `replay-intent` | 487 | 423 | 0 | 0 |
| `snapshot-map` | 659 | 123 | 51 | 77 |
| `snapshot-pin` | 130 | 780 | 0 | 0 |

**ok** means the run finished and every rule held. **refused** means the engine declined to resume before touching anything. **failed** means it stopped with an error. **wrong** means it finished without complaint but broke a rule: a double charge, a refund paid without approval, a hotel hold never released.

1. **Every edit passes a normal run.** Each one finishes with every rule holding when started fresh. Yet 48 resumes under `replay-name` and 77 under `snapshot-map` finished wrong.
2. **Checking arguments during replay is not enough.** `replay-args` cuts wrong results from 48 to 9. All 9 happen at a `*` pause: the old code sent a step to the world but died before saving it, and the new code no longer makes that step next. So the step happens again, such as `charge-after-packing` at `1*`: *customer charged 2 times*.
3. **Saving each step before sending it closes that gap here.** `replay-intent` writes down "about to charge 100" first. In every tested case it was never wrong and never failed, and it finished as many runs as `replay-args` (487). The price is 47 more refusals, and a slower save (see [Speed](#speed)).
4. **Snapshots resume the most edits and go wrong the most.** `snapshot-map` finished 659 runs, more than any other strategy, but 77 of them broke a rule.

## Try it

Needs Go 1.26.

```sh
git clone https://github.com/himanishpuri/twoways
cd twoways
go build -o twoways .
```

**Sweep** every edit, pause point and strategy, and write the HTML report:

```sh
./twoways sweep -generate -html report.html examples/*
```

```text
== checkout: Online checkout: reserve stock, charge the card, wait for packing, ship, send a receipt

5 written edits x 10 pause points
strategy       ok          refused      failed    wrong
replay-name    25 (50.0%)  15 (30.0%)   4 (8.0%)  6 (12.0%)
replay-args    25 (50.0%)  21 (42.0%)   3 (6.0%)  1 (2.0%)
replay-intent  25 (50.0%)  25 (50.0%)   0 (0.0%)  0 (0.0%)
snapshot-map   42 (84.0%)  0 (0.0%)     3 (6.0%)  5 (10.0%)
snapshot-pin   0 (0.0%)    50 (100.0%)  0 (0.0%)  0 (0.0%)

charge-after-packing: Charge the card after the warehouse has packed the order
strategy       0  0*  1  1*  2  3  3*  4  4*  5
replay-name    ✓  ✓   ✓  ✗   –  –  –   –  –   –
replay-args    ✓  ✓   ✓  ✗   –  –  –   –  –   –
replay-intent  ✓  ✓   ✓  –   –  –  –   –  –   –
snapshot-map   ✓  ✓   ✓  ✗   ✗  ✗  !   ✓  ✓   ✓
snapshot-pin   –  –   –  –   –  –  –   –  –   –
...
```

A **pause point** `3` means the old code stopped after its third call to the world was saved. `3*` means it had also sent the fourth call, a step, but died before saving it.

**Explain** one cell:

```sh
./twoways explain -at 3 -mode snapshot-map examples/checkout charge-after-packing
```

```text
The old code made these calls, then paused:
   1. step stock.reserve("o-1001") -> "stock.reserve:ok"
   2. step payments.charge("o-1001",100) -> "payments.charge:ok"
   3. wait warehouse.packed("o-1001") -> true

Deployed charge-after-packing: Charge the card after the warehouse has packed the order
Resumed with snapshot-map.

The new code made these calls:
   4. step payments.charge("o-1001",100) -> "payments.charge:ok"
   5. step shipping.send("o-1001","12 Hill Road") -> "shipping.send:ok"
   6. step email.receipt("mia@example.com",100) -> "email.receipt:ok"

Result: {"order":"o-1001","paid":100,"payment":"payments.charge:ok"}

wrong: customer charged 2 times
```

**Run** it for real, with the state saved on disk. Stop the old code after event 3, then resume with the edit:

```sh
./twoways run -dir /tmp/order -mode snapshot-map -stop-after 3 examples/checkout
./twoways run -dir /tmp/order -mode snapshot-map examples/checkout charge-after-packing
```

```text
Starting the original workflow with snapshot-map.
    1. step stock.reserve("o-1001") -> "stock.reserve:ok"
    2. step payments.charge("o-1001",100) -> "payments.charge:ok"
    3. wait warehouse.packed("o-1001") -> true
Stopped after event 3. Run again to resume.
Resuming charge-after-packing with snapshot-map after event 3.
    4. step payments.charge("o-1001",100) -> "payments.charge:ok"
    5. step shipping.send("o-1001","12 Hill Road") -> "shipping.send:ok"
    6. step email.receipt("mia@example.com",100) -> "email.receipt:ok"
Result: {"order":"o-1001","paid":100,"payment":"payments.charge:ok"}
wrong: customer charged 2 times
twoways: the run broke the rules in check.flow
```

## How it works

```mermaid
flowchart LR
    A["Run the old code once.<br/>Save every call and a snapshot after each"] --> B["Pick a pause point:<br/>0, 0*, 1, 1*, ..."]
    B --> C["Fake world already holds<br/>the calls made before the pause"]
    C --> D["Deploy the edit.<br/>Resume with one strategy"]
    D -->|engine declines| R[refused]
    D -->|error| F[failed]
    D -->|finishes| J{"check.flow on the<br/>world's log"}
    J -->|rules hold| OK[ok]
    J -->|a rule breaks| W[wrong]
```

- Workflows are written in a small subset of Go and compiled to bytecode for a tiny virtual machine. Go cannot save a running goroutine, but the VM's whole state is plain data, so it can be snapshotted between any two calls to the world.
- Every call to the world has an **idempotency key**: `run/<call number>`. If a step arrives again with a key the world has seen, it returns the first result instead of doing it twice.
- Each example has a `check.flow` with the rules every finished run must follow, such as "the customer is charged exactly once". Verdicts look only at what reached the world and at the workflow's result, never at the engine's own bookkeeping.

The five strategies:

| Strategy | How it resumes | When it refuses |
|---|---|---|
| `replay-name` | Reruns the new code from the top, feeding it the saved results | A call's kind or name differs from the history, or the new code ends early |
| `replay-args` | Same | Also when a call's arguments differ |
| `replay-intent` | Same as `replay-args`, and saves each step before sending it | Also when a step that may have happened is not the new code's next call |
| `snapshot-map` | Restores the saved variables by name at the same call in the new code | That call is missing or appears a different number of times, or a variable is missing |
| `snapshot-pin` | Restores the exact saved state | The compiled code changed at all |

[docs/DESIGN.md](docs/DESIGN.md) covers the language, file formats, and why `replay-intent` cannot finish wrong when the new code is right on a fresh run.

## Does it survive a real crash?

The sweep simulates pauses. `twoways crash` checks the same engine against real process deaths. It runs `twoways run` as a child process and kills it with `SIGKILL` at every event in four places: before the step reaches the world, right after it, halfway through writing the save, and right after the save. Then it restarts the child and compares what the world received with an uninterrupted run. This covers `replay-intent` and `snapshot-pin`.

```sh
./twoways crash examples/*
./twoways crash -no-keys examples/*   # the world ignores idempotency keys
```

| | kills | recovered | repeated steps absorbed by keys | repeated steps that reached the world |
|---|---:|---:|---:|---:|
| with keys | 128 | 128 | 44 | 0 |
| `-no-keys` | 128 | 84 | 0 | 44 |

Without keys, 44 of the 128 kills lead to a step happening twice. With keys, every one of those repeats is caught.

## Speed

`go test -bench . -count 5 ./internal/engine` with the saved state on an Intel i5-1335U laptop's NVMe disk (btrfs), not in memory. Medians of 5 runs, range in brackets.

**Resuming:** open the saved state and reach the next new call, for a workflow with N finished steps.

| N | replay | snapshot |
|---:|---:|---:|
| 10 | 95 µs (92–97) | 21 µs (21–22) |
| 100 | 490 µs (469–501) | 21 µs (21–22) |
| 1,000 | 3.8 ms (3.8–4.0) | 22 µs (21–23) |
| 10,000 | 42.5 ms (40.2–43.6) | 23 µs (19–23) |

Replay rereads and reruns the whole history, so it grows with N. A snapshot restores one small state, so it stays flat.

**Saving one step:** the world call plus every disk write and sync the strategy makes for it.

| Strategy | Time per step |
|---|---:|
| `replay-args` | 2.0 ms (2.0–3.0) |
| `replay-intent` | 7.7 ms (7.4–8.0) |
| `snapshot-pin` | 8.5 ms (8.0–8.8) |

`replay-intent` syncs the journal twice per step, before and after. A snapshot writes a new file, renames it and syncs the folder each time. Disk syncs dominate all three.

## Test your own workflow

Make a folder with four things:

```text
myflow/
├── scenario.json     title, input, and replies the fake world should give
├── workflow.flow     the current code
├── check.flow        the rules every finished run must follow
└── edits/
    └── *.flow        changed versions; the first line is a // title
```

```json
{"title": "Send a welcome email", "input": {"email": "a@example.com"}, "replies": {}}
```

```go
// workflow.flow
package flow

func workflow(user record) record {
	step("email.welcome", user.email)
	return record{"sent": true}
}
```

```go
// check.flow: return "" when every rule holds, or say what broke.
package flow

func check(effects list, result record) string {
	sent := 0
	for _, e := range effects {
		if e.label == "email.welcome" {
			sent++
		}
	}
	if sent != 1 {
		return "welcome email sent " + str(sent) + " times"
	}
	return ""
}
```

Then run `./twoways sweep -generate myflow`. `effects` is the world's log: a list of records with `kind`, `label`, `args` and `result`. By default the world answers a step with `"<label>:ok"` and a wait with `true`; `replies` overrides that by label, or by exact call such as `"manager.approve(\"r3\",2500)": false`.

## Limits

- **A small made-up language, not your production engine.** The strategies model common designs. They are not copies of any particular product.
- One workflow runs at a time, with no parallel steps inside it, no timers and no outside signals.
- Verdicts are only as good as each `check.flow`. A rule nobody wrote cannot fail.
- Generated edits are mechanical changes (move, delete or insert a line, change a number, reverse a loop, rename a variable), not a sample of real-world edits. Their percentages compare the strategies with each other. They do not predict how often real deployments break.
- The crash test kills processes. It does not simulate power loss, so it trusts the file system to keep data it has synced.

## Code map

```text
main.go                 command line: sweep, explain, run, crash
internal/lang/          workflow language: values, compiler, VM, snapshots
internal/world/         fake outside world, in memory and over HTTP
internal/engine/        resume loop for all five strategies, on-disk store
internal/scenario/      loads an example folder and judges a run
internal/sweep/         pauses, edits, strategies, verdicts; generated edits
internal/report/        terminal table, HTML heatmap, JSON
internal/crash/         kills child processes and checks recovery
examples/               checkout, refunds, trip
docs/                   design notes, graphics, sample report
```

## Licence

MIT. See [LICENSE](LICENSE).
