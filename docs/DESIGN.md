# How twoways works

This document explains the parts of twoways that the README skips: the words it uses, the workflow language and its virtual machine, the files it writes, the five recovery strategies, and what the tests prove.

## Words

| Word | Meaning |
|---|---|
| step | A call that changes the outside world, written `step("payments.charge", id, total)` |
| wait | A call that asks the outside world something and waits for the answer, written `wait("manager.approve", id)` |
| event | One completed step or wait. Events are numbered from 1 |
| world | The fake outside world. It logs every call it receives, and that log is what verdicts are judged on |
| pause point `k` | The old code stopped after event `k` was saved. `0` means before anything happened |
| pause point `k*` | The old code also sent step `k+1` to the world, but stopped before saving it. This point exists only when event `k+1` is a step |
| edit | A changed version of the workflow, deployed while it is paused |
| strategy | One way to resume a paused workflow (see below) |

## Why a virtual machine

A durable workflow must survive its process dying. There are two classic ways to do that:

- **Replay.** Save the result of every call. After a restart, run the code again from the top and hand it the saved results instead of calling the world again. Nothing but the results is saved, so the code must make the same calls in the same order every time.
- **Snapshot.** Save the program's state itself (its variables and where it was) and continue from there.

Go cannot save a running goroutine's stack, so snapshots need a program whose whole state is plain data. twoways therefore compiles workflows to bytecode for a small stack machine (`internal/lang`). Two rules keep that state small:

1. `step` and `wait` are only allowed as a whole statement or as the whole right side of `x := ...` or `x = ...`, and only in the entry function. So at every pause there is exactly one call frame, and the operand stack is empty.
2. Values never change in place: there is no index or field assignment, and `append` copies.

Because of rule 1, a snapshot is just "the variables in scope at this call, plus the result the call returned". Because of rule 2, saving and restoring those variables cannot share state by accident.

## The workflow language

Workflow files end in `.flow` so Go tools skip them. They use Go syntax and are parsed with `go/parser`.

- **Values:** `nil`, whole numbers (`int64`), strings, booleans, lists and records. JSON numbers must be whole.
- **Statements:** `:=`, `=`, `+=`, `-=`, `++`, `--` on a plain variable; `if`, `else if`, `else`; three-part and condition-only `for`; `for i, x := range xs`; `break`; `continue`; `return` with zero or one value.
- **Expressions:** literals, `+ - * / %`, comparisons, `&& || !`, unary `-`, `r.field`, `xs[i]`, `record{"k": v}`, `list{a, b}`, helper calls and the builtins `len`, `append` and `str`.
- `+` joins two ints or two strings. `<`, `<=`, `>`, `>=` compare two ints or two strings. `==` and `!=` compare any two values deeply.
- **Functions:** one entry function (`workflow`, or `check` for the rules file) plus helper functions. Helpers cannot call `step` or `wait`. Type names (`int string bool list record any`) document parameters and are not enforced.
- **No shadowing:** declaring a name that is already visible is a compile error. Sibling blocks may reuse a name. This makes "restore variables by name" well defined.
- **Range loops** keep the list and the position in hidden variables `.list<depth>` and `.index<depth>`. They are saved in snapshots like any other variable.
- **Rejected with a position:** imports, closures, goroutines, `defer`, `switch`, maps, floats, labels, type declarations, methods, conversions and multiple assignment.
- **Fuel:** a run may execute at most 1,000,000 instructions between two calls to the world, then it stops with `ran too long without a step or wait`. Helper calls may nest 10,000 deep.

Go's parser needs parentheses around a composite literal in a `for` header: write `for _, x := range (list{1, 2})`.

The compiled program has a hash (`Program.Hash`) over its instructions, constants, functions and call sites. Variable names, line numbers and comments are not part of it, so renaming a variable keeps the hash.

## Files

`twoways run -dir STATE` keeps a run's state on disk.

- **`meta.json`** holds the strategy and the input. Opening the folder with another strategy or input is an error.
- **`journal`** (replay strategies) is append-only. Each line is a CRC-32 checksum in 8 hex digits, a space and a JSON record such as `{"args":["o-1001",100],"kind":"step","label":"payments.charge","result":"payments.charge:ok","seq":2,"type":"done"}`. `replay-intent` also writes `"type":"intent"` records, without a result, before each step. Every line is synced to disk before the run continues. On open, a damaged last line is treated as a torn write and cut off. A damaged line followed by more lines is reported as corruption.
- **`snapshot.json`** (snapshot strategies) is `{"done": 3, "snapshot": {...}}`. It is replaced atomically: write a temporary file, sync it, rename it over the old one and sync the folder.
- **`world.jsonl`** is the fake world's log when no `-world` URL is given, one call per line.

## Idempotency keys

Call number `n` of a run gets the key `<run>/<n>`. When the world receives a step whose key it has seen before:

- with the same label and arguments, it returns the earlier result and does not repeat the step;
- with different ones, it fails with `idempotency key run/2 was already used for payments.charge("o-1001",100)`.

Waits are questions, not changes, so they are never deduplicated.

## The five strategies

| Name | How it resumes | When it refuses |
|---|---|---|
| `replay-name` | Reruns the new code from the top, feeding it the saved results | Kind or label differs from the history at any position, or the new code ends before using all of the history |
| `replay-args` | Same | Also when the arguments differ |
| `replay-intent` | Same as `replay-args`, and saves each step's kind, label and arguments before running it | Also when a saved but unfinished step differs from the new code's next call |
| `snapshot-map` | Finds the same call site in the new code and restores variables by name | The site is missing or ambiguous, or a variable in scope there is missing from the snapshot |
| `snapshot-pin` | Restores the exact saved state | The compiled code differs |

A refusal always happens before the new code makes any call to the world. A runtime error while history is still being replayed also counts as a refusal, because nothing new has happened yet.

`snapshot-map` finds the site by kind, label and position among sites with the same kind and label. If the old code had one `wait("manager.approve")` and the new code has two, it cannot tell which one is "the same", and refuses.

## Verdicts

| Verdict | Rule |
|---|---|
| ok | The run finished and `check.flow` returned `""` |
| refused | The engine declined to resume |
| failed | Any other error, such as an idempotency key reused for a different call |
| wrong | The run finished, but `check.flow` returned a message |

An ok verdict also says whether the run finished like the new version, like the old version or as a mix of both, by comparing the world's log and the result with uninterrupted runs of each.

## How a pause is simulated

The sweep runs the old code once from start to finish. It saves every event, a snapshot after every event (and one before the first), and the world's log. For pause point `k` it then:

1. starts a new fake world that already holds the first `k` calls of that log (plus call `k+1` for `k*`);
2. gives the engine the first `k` events, or the snapshot after event `k`;
3. for `k*` under `replay-intent`, also gives it event `k+1` as a saved intent, because that strategy would have written it before sending the step;
4. resumes the edit and judges the result.

`twoways crash` checks that this simulation matches reality. It runs `twoways run` in a child process, kills it with `SIGKILL` before a step, after a step, halfway through writing the save, or after the save, restarts it, and compares the steps the world received with an uninterrupted run.

## Why `replay-intent` cannot finish wrong

**Claim.** If `replay-intent` resumes an edit and the run finishes, the world ends up with exactly the calls a fresh, uninterrupted run of the new code would make. So if the new code passes its rules on a fresh run, the resumed run passes them too.

**Assumptions.**

1. The workflow is deterministic: given the same input and the same results, it makes the same calls. The language has no clock, randomness or input other than call results, so this holds.
2. The world gives the same answer to the same call, and a step repeated with the same key returns its first result without happening again.
3. The new code passes its rules on a fresh run.

**Argument.** `replay-intent` only resumes if each of the `k` saved events matches the new code's call at the same position exactly: kind, label and arguments. A fresh run of the new code against the same world would make those same `k` calls and, by assumption 2, get the same answers. So after replay the new code is in exactly the state the fresh run would be in after `k` events. If a step was saved as an intent but not as done, the engine only continues when the new code's next call is that step. It sends the step with the same key, so the world returns the original result if the step already happened, and performs it otherwise. Either way the state again matches a fresh run. From then on the run is live, so it is a fresh run of the new code. By assumption 3 its rules hold.

`TestProperties` checks the conclusion directly: for every ok cell under `replay-intent`, the world's log and the result equal those of a fresh run of the new code.

The same reasoning covers `snapshot-pin`: an equal hash means the code did not change, so it is an ordinary restart of the old code, which passes its rules.

The other three strategies have no such guarantee, and the sweep shows where each one goes wrong.

## What the tests cover

| Test | What it checks |
|---|---|
| `internal/lang` | Arithmetic, logic, loops, helpers and recursion; one rejection per unsupported construct with its position; shadowing; fuel; runtime errors; and that saving a snapshot at every pause of a nested-loop workflow, encoding it as JSON and restoring it gives the same remaining calls and result |
| `internal/engine` | Unchanged code resumes from every event under all five strategies with the same log; each refusal message; key reuse; a store reopened after every event continues correctly; a torn last journal line is cut off and a damaged middle line is reported |
| `internal/scenario` | The original workflow and every written edit pass their rules on a fresh run. If an edit failed here it would be a bug in the example, not a finding |
| `internal/sweep` | Hand-worked verdicts for eleven cells (`TestAnchors`); unchanged code is ok everywhere; `replay-intent` and `snapshot-pin` are never wrong; every `replay-intent` ok equals a fresh run of the new code; generated edits are deterministic and each passes a fresh run |
| `internal/world` | The HTTP world behaves like the in-memory one |
| `main_test.go` | The two-command `run` story, `crash` with and without idempotency keys, and usage errors |

## Known gaps

- If the process dies after saving an intent but before the step reaches the world, `replay-intent` treats the step as possibly done. With an edit that changes that step, it refuses, even though nothing happened yet.
- One workflow runs at a time, with no parallel steps inside it, no timers and no signals from outside.
- The fake world answers deterministically. Real services can answer differently on a retry.
- `twoways crash` kills the process. It does not simulate power loss, so it trusts that the file system keeps data that was synced.
- Generated edits are mechanical changes, not a sample of the edits people make. Their percentages compare strategies with each other. They do not predict how often real deployments fail.
