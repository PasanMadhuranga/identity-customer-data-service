# Background Jobs

Some work outlives the request that asks for it, and has to survive a restart and run on one node at a time: removing the values of a deleted schema attribute from millions of profiles is one. CDD runs such work as **background jobs**, rows of the `background_jobs` table that one runner on every node picks up.

The job types today:

| Type | What it does | Recorded by |
|---|---|---|
| `attribute_purge` | Removes the values of deleted schema attributes from the profiles of an organization tree. See [Deleting an attribute](profile-schema.md#deleting-an-attribute). | A schema attribute, scope or schema delete, and the schema sync from IS |
| `blocking_index_reconcile` | Brings the blocking keys of each sub organization in line with the unification rules that run in it: removes the keys of rules that no longer run there, indexes the rules that run and have no keys, and indexes again a shared rule whose attribute type or method changed. One job per tree, keyed by the primary organization, so changes merge into it. Its progress is the next sub organization, in the order of their IDs. | A change of a shared rule or its sharing policies, of a schema attribute or its sharing policies, of the organization access, or of the organizations of a tree |

---

## The runner

- **On start.** Every node starts the runner with the server. It reads the job table at once, so each job type knows its pending jobs before the first run, and runs the jobs that no other node holds.
- **With nothing to do.** The runner is idle. Each node reads the job table every 30 seconds, which is how a job recorded on another node reaches it. Nothing else runs.
- **When a job is recorded.** The node that recorded it starts it at once. Another node can take it at its next check if the first node is busy or stops.
- **One node at a time.** A node claims a job under a lease of 2 minutes and renews it as the job goes. Another node takes the job over only after the lease ends.
- **Progress.** A job stores its progress as it goes, as JSON its type defines. A run that stops, by a graceful stop, a killed node or a failure, resumes from it.
- **On stop or restart.** A graceful stop ends the running job at once and gives up its lease, so any node, the restarted one included, resumes it from its progress at its next check. It is not counted as a failed attempt. A killed node cannot give up its lease, but loses nothing that was stored: once the lease ends, after up to 2 minutes, any node resumes the job from its progress.

The runner has no settings. Its timings are fixed: a check every 30 seconds and a lease of 2 minutes.

---

## Merging requests

A job has a type and a key, which are unique together. A request for work that a pending job of the same type and key already covers merges into it: the job takes the new payload and its next `generation`. A run records the generation it starts from, so a run that a merge overtook runs again from the beginning when it finishes. Ten requests while a job waits make one run.

A job with an empty key gets its own ID as key, so it never merges. Each attribute purge is such a job.

---

## Failures and retries

A run that fails records the error in `last_error` and is tried again from its progress after a delay: 30 seconds after the first failure, doubling after each one, up to 30 minutes. After 10 failed attempts the job stops with `status = 'failed'` and keeps its error. A new request for the same type and key makes a failed job pending again.

A failed job is left for an operator to look at. What it holds still applies: a failed attribute purge, for example, still hides its values from reads and still holds the attribute name.

---

## Watching jobs

The runner logs at `INFO` when a job finishes or stops before the end, at `WARN` when a run fails and will be tried again, and at `ERROR` when a job stops as failed. A job type logs its own progress; the attribute purge logs when it starts, every 100,000 profiles, and the number of profiles it changed.

The jobs are the rows of `background_jobs`:

| Column | Meaning |
|---|---|
| `job_type`, `job_key` | What the job is, and the key that requests merge on |
| `org_id`, `primary_org_id` | The organization whose change made the job, and the tree it covers |
| `status` | `pending`, running or not; `failed`; or `done` |
| `payload` | What the job does, as JSON its type defines |
| `progress` | How far the run got, as JSON its type defines; empty before it starts |
| `generation`, `run_generation` | The requests merged in, and the one the current run started from |
| `attempts`, `last_error`, `not_before` | The failed runs, the last error, and when the job can run again |
| `lease_owner`, `lease_until` | The node that holds the job, and until when |

A job that did all its work is kept with `status = 'done'` for 60 seconds, twice the check interval, so that every node sees it end at its next check and drops what it kept in memory for it; the next check after that removes the row. A job type can rely on the done row until then: the attribute purge holds the attribute name, so that a new attribute of that name is not hidden by a node that has not yet seen the purge end. A new request for the same type and key makes a done job pending again, from the beginning.

---

## A database without the table

A database created before `background_jobs` was added keeps working without it: the work that would record a job is done as before, and the server logs a warning once. For the attribute purge, the values of a deleted attribute then stay on the profiles. Once the table is created from `dbscripts/`, the jobs run within 30 seconds, without a restart. Each node asks the database catalog whether the table exists, so the database logs no error.
