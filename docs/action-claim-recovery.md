# Recover interrupted action claims

The action journal records a claim before it runs an action. A `running` row
can mean that an action is active in another process, or that a process stopped
before it stored an outcome. The journal cannot distinguish these cases.

## Safe operator procedure

1. Stop new action submissions. Keep the journal and its write-ahead log files.
2. Check every process and service that can use this journal. If any process may
   still run the action, do not change the row. Coordinate with its operator.
3. If the action is no longer active, preserve a verified backup of the journal
   before inspection. Use the application's supported backup procedure when
   available. Do not copy only the main SQLite file while the application is
   running.
4. Inspect the row by action ID using a read-only SQLite connection. Confirm
   the action name and request identity match the original request. Do not
   expose private request input in logs or support reports.
5. Check the external system that the action affects. Use its authoritative
   record or an approved provider read to determine whether the requested
   change occurred. Record the evidence and its source.
6. If the change occurred, do not run the action again. Escalate for a supported
   way to record or reconcile the outcome. Do not edit or delete journal rows.
7. If the result remains unknown, keep the claim unchanged and escalate. Do not
   infer failure from elapsed time, restart count, or lack of a local response.
8. Retry only after authoritative evidence confirms that the external change
   did not occur and an approved operator has reviewed the evidence. The current
   runner has no safe reset or retry operation for a `running` claim. Do not
   modify the database manually or trigger an automatic retry.
9. Resume submissions only after the claim has a resolved outcome through a
   supported process and the journal and external state agree.

A second runner that opens the same journal while an action is active sees the
existing `running` outcome. It does not execute or authorize that request again.
A process restart does not make a `running` claim safe to repeat.
