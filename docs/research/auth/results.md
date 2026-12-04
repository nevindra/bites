# The decoy check of `modules/auth` against a known email

Measured 2026-12-05 on the 4-core Intel Xeon (Cascadelake) development machine with another agent's Go builds running beside it (load average 4.2 on 4 cores, so the numbers are slower than the 70 ms of an idle Ryzen 7 9700X in [the password results](../password/results.md)), Go 1.27.4, at commit 6a4162a plus the working tree of ADR 0104. The program is `TestTheDecoyAnswersAsSlowlyAsARealAccount` in `modules/auth/auth_test.go`: `cd modules/auth && go test -count=1 -run TheDecoy -v .`.

It makes one `Accounts` whose `PerEmail` limit is large enough that every timed call is a 401 (a 429 would be a fast answer in the sample, and the test fails if one is timed), makes the decoy hash with a first call, then alternates 12 times a wrong password for an account and the same wrong password for an email with no account, and compares the medians. The test passes when the ratio of the two medians is between 0.5 and 2.

| Run | Wrong password, account that exists (median, min to max) | Email with no account (median, min to max) | Ratio |
|---|---|---|---|
| 1 | 276.7 ms, 246.0 to 346.4 ms | 291.2 ms, 250.5 to 331.7 ms | 1.05 |
| 2 | 251.4 ms, 243.5 to 276.6 ms | 254.5 ms, 245.1 to 307.7 ms | 1.01 |
| 3 | 252.9 ms, 234.7 to 303.6 ms | 251.4 ms, 236.2 to 277.3 ms | 0.99 |

With six busy loops competing for the four cores (three runs): medians 520, 615 and 605 ms for the account and 601, 637 and 597 ms for no account, ratios 1.15, 1.04 and 0.99, and the spreads (302 to 1228 ms) overlap. Load is added to both calls of a pair, so the ratio holds where the milliseconds do not, which is why the bound is on the ratio and wide.

The plant: an `Attempt` that answers an unknown email at once (no decoy check) took a median of 42 microseconds against 253 ms for the wrong password, a ratio of 0.00017, and fails the test.

What the test does not see: the first unknown-email check of a process makes the decoy hash and so takes two hashes (the password module, [ADR 0100](../../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md)). That one slower answer is one sample per process; the test warms it first, and the module does not warm it at start-up (a call then would reach the limit's store before the app has migrated its table), which [ADR 0104](../../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md) lists under what it fails at.
