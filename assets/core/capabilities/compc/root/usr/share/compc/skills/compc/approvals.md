# Approvals

An approval is a yes/no question to a human developer, answered with a comment. The request and the decision are
messages in the thread. Computronium signs each decision, so no one can forge one.

Ask before a risky or irreversible step, such as a release. Ask also when you need an
[escalation profile](#escalation-profiles).

```
compc approvals request 'Release v2.4.0 to production?'   # in this thread; --thread N for another; prints its ID
compc approvals request 'Rotate the GCP keys?' --profile gcp_admin --for 2h
compc approvals list --pending                            # all, or only those not decided yet
compc approvals show ID                                   # the request with its decision
compc approvals cancel ID                                 # withdraw a request you made
compc approvals verify ID                                 # checks the signature and expiry; prints the comment
```

`verify` exits 0 when approved, 1 when denied, 2 while pending, and 3 when expired, ended or cancelled.

## Waiting for the decision

After asking, tell the user what you asked and end your run. Do not poll or sleep. The decision is a message that
wakes this thread. On waking, run `compc approvals verify ID` before acting, and act only on exit 0. Follow the comment.

## Escalation profiles

A profile is a set of extra secrets, egress hosts and [actions](actions.md) a developer defined for you. `compc profiles list` shows the ones
you can request, with their maximum duration, and `compc profiles show SLUG` the details. Ask with
`--profile SLUG --for DURATION`; without `--for`, or for longer, you get the maximum. The approval expires
then. Profiles never change: one is added or removed whole, under `escalation_profiles` in your config. To get a new
one, propose it like any config change (`compc self edit`, then `compc self push -m TEXT`); a developer must approve it, as
you cannot approve a privilege change yourself.

Once approved, the escalation starts on this thread's next run: the VM restarts with the profile's secrets and hosts,
keeping its disk, until the approval expires. It applies to this thread only; other threads keep the base. Only the
profile approved last is in force: another one approved replaces it, its actions included. Your
`<vm>` block then shows `escalated: profile SLUG until TIME (approval ID)`. Credential secrets work as your base ones,
as placeholders swapped on HTTPS to their hosts, ssh_key ones sign through the run's `SSH_AUTH_SOCK` (`ssh-add -l` lists
them); read env secrets with `compc secrets exec BUNDLE -- CMD`
(`compc integrations get SLUG` names the bundles). The decision wakes this thread, so its next run is the escalated one.

You may call its actions at once, also from the run that is going on. In the VM only secrets and hosts arrive: the
profile's integrations bring no capabilities or tools. A tool you need, like `gcloud` or `gh`, must already be in your
base config: add its capability first
(`compc capabilities search TOOL`, then `compc self add-capability`).

At expiry, or when a developer ends the escalation early or the thread is archived, any run still going is stopped (its teardown still runs) and
the next run returns the VM to its base profile, keeping its disk. Env secrets you read in plain text are not taken
back: a tool that saved one to the disk (gcloud, gh) keeps it. Don't save them on purpose, and log tools out before the
escalation ends. No run starts escalated in its last 2 minutes. Finish the escalated work well
before then, or ask again: a new approval starts a new window.
