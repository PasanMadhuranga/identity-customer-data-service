# Background Jobs

Some work outlives the request that asks for it, and has to survive a restart and run on one node at a time: removing the values of a deleted schema attribute from millions of profiles is one. CDD runs such work as **background jobs**, rows of the `background_jobs` table that one runner on every node picks up.

The job types today:

| Type | What it does | Recorded by |
|---|---|---|
| `attribute_purge` | Removes the values of deleted schema attributes from the profiles of an organization tree. See [Deleting an attribute](profile-schema.md#deleting-an-attribute). | A schema attribute, scope or schema delete, and the schema sync from IS |
| `blocking_index_reconcile` | Brings the blocking keys of each organization in line with the unification rules that run in it: removes the keys of rules that no longer run there, indexes the rules that run and have no keys, and indexes again a rule whose attribute type or method changed. One job per change, run in order for each tree, so one run at a time writes the index of an organization. Its progress is the organization it is in, in the order of their IDs. | A change of a rule, of the sharing policies of a rule or a schema attribute, of a schema attribute, of the organization access, or of the status of a sub organization |

---

## The runner

- **On start.** Every node starts the runner with the server. It reads the job table at once, so each job type knows its pending jobs before the first run, and runs the jobs that no other node holds.
- **With nothing to do.** The runner is idle. Each node reads the job table every 30 seconds, which is how a job recorded on another node reaches it. Nothing else runs.
- **When a job is recorded.** The node that recorded it starts it at once. Another node can take it at its next check if the first node is busy or stops.
- **One node at a time.** A node claims a job under a lease of 2 minutes. While the run works, the runner renews the lease every 30 seconds, also during a long step that saves no progress. Another node takes the job over only after the lease ends. When the runner finds that another node took its job, or that the job was cancelled, it stops the run.
- **One job at a time on a node.** A node runs the jobs it can claim one after the other. The jobs run in parallel only on different nodes.
- **Progress.** A job stores its progress as it goes, as JSON its type defines. A run that stops, by a graceful stop, a killed node or a failure, resumes from it.
- **On stop or restart.** A graceful stop ends the running job at once and gives up its lease, so any node, the restarted one included, resumes it from its progress at its next check. It is not counted as a failed attempt. A killed node cannot give up its lease, but loses nothing that was stored: once the lease ends, after up to 2 minutes, any node resumes the job from its progress.

The runner has no settings. Its timings are fixed: a check every 30 seconds and a lease of 2 minutes.

---

## Jobs in parallel and in order

Each request is one job, and the database gives each job the next `job_seq`. Many jobs can have the same type, tree and initiator.

The handler of a job type says how its jobs run:

- **In parallel.** Each job runs on its own, so a job does not wait for another. Each attribute purge is such a job: the purge of an attribute in one organization does not wait for the purge of another attribute.
- **In order.** The jobs of a type form one lane for each tree, `(job_type, primary_org_id)`. The runner starts a lane at its oldest job, the head, and takes the pending jobs after it, up to 100, into the same run: a **batch**. The jobs of the batch are `running` until the run ends, and then all become `done`. A job recorded during the run stays `pending`, and the next batch starts with it. So ten requests while a lane waits make one run, and no request is lost in a run that started before it. The blocking index reconcile runs in order, so that one run at a time writes the index of a sub organization.

Only the head of a lane can be claimed, and the claim locks the jobs of the lane, so two nodes never run two batches of one lane.

---

## Payload and progress

Each job stores its work as JSON in `payload`, in one shape for every job type:

```json
{
  "action": "rebuild_blocking_keys",
  "scope": {"child_orgs": {"mode": "all"}},
  "resource": {"attribute_names": ["traits.email"]}
}
```

| Field | Meaning |
|---|---|
| `action` | What the job does, as a verb and an object, unique across the job types |
| `scope` | The organizations that the job changes, relative to `initiator_org_id`. `self` includes the initiator, and `child_orgs` has the shape of the sharing APIs: `mode` `all` reaches every organization below the initiator, and `selected` reaches the organizations in `orgs`, each by its `reach`, `org` or `subtree`. A job can name an organization at any depth. Without a scope, a job changes the initiator and every organization below it. |
| `resource` | The data that the job changes, as its action defines. A job on all data of its scope has none. |

| Action | Job type | Scope | Resource |
|---|---|---|---|
| `purge_attribute_values` | `attribute_purge` | The organization that deleted the attributes, and every organization below it | `attribute_scope`, `application_identifier` for application data, and `attribute_names` |
| `reconcile_blocking_keys` | `blocking_index_reconcile` | The organization whose rule changed, and the organizations below it when the rule is shared; a sub organization whose status changed; or the organizations below the organization whose access, policy or schema changed | None |
| `rebuild_blocking_keys` | `blocking_index_reconcile` | The same as `reconcile_blocking_keys` | `attribute_names`: the attributes whose keys can have changed shape |

A batch changes the union of the scopes of its jobs.

A job that walks organizations stores its `progress` as the organization that the run is in and the state of the job type there:

```json
{"org_id": "9b2e4c71-5d8a-4f3e-a6b0-2c7d1e8f4a95", "state": {"profile_id": "p-123"}}
```

The runner walks the organizations in the order of their IDs. A run that resumes skips the organizations before `org_id` and gives that one its `state`: for the attribute purge, the last profile it finished there; for the blocking index reconcile, the attributes it started to index there, which it indexes again. After each organization, it stores the next one with no state.

---

## Failures and retries

A run that fails records the error in `last_error` on its job, the head of its batch, and is tried again from its progress after a delay: 30 seconds after the first failure, doubling after each one, up to 30 minutes. The job, and its batch, stay `running` while they wait, so the retry has the same batch. After 10 failed attempts the job stops with `status = 'failed'` and keeps its error. The other jobs of its batch become `failed` too, and the next job of the lane starts a new batch.

A failed job is left for an operator to look at. What it holds still applies: a failed attribute purge, for example, still hides its values from reads and still holds the attribute name.

---

## Watching jobs

The runner logs at `INFO` when a job finishes or stops before the end, at `WARN` when a run fails and will be tried again, and at `ERROR` when a job stops as failed. A job type logs its own progress; the attribute purge logs when it starts, every 100,000 profiles, and the number of profiles it changed.

The jobs are the rows of `background_jobs`:

| Column | Meaning |
|---|---|
| `job_seq` | The order of the jobs, an `INT` identity |
| `job_id` | The ID of the job |
| `job_type` | What the job is |
| `primary_org_id`, `initiator_org_id` | The tree the job covers, and the organization whose change made it |
| `status` | `pending`; `running`, in a run or waiting for a retry; `failed`; or `done` |
| `payload` | What the job does: its action, scope and resource |
| `progress` | How far the run got: the organization it is in and the state of its type there; only the head of a batch has it |
| `attempts`, `last_error`, `not_before` | The failed runs, the last error, and when the job can run again |
| `lease_owner`, `lease_until` | The node that holds the job, and until when; only the head of a batch has them |

A job that did all its work is kept with `status = 'done'` for 60 seconds, twice the check interval, so that every node sees it end at its next check and drops what it kept in memory for it; the next check after that removes the row. A job type can rely on the done row until then: the attribute purge holds the attribute name, so that a new attribute of that name is not hidden by a node that has not yet seen the purge end.

---

## A database without the table

A database created before `background_jobs` was added keeps working without it: the work that would record a job is done as before, and the server logs a warning once. For the attribute purge, the values of a deleted attribute then stay on the profiles. Once the table is created from `dbscripts/`, the jobs run within 30 seconds, without a restart. Each node asks the database catalog whether the table exists, so the database logs no error.
