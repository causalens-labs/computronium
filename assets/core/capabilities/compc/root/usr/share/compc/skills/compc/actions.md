# Actions

An action is a script called by name with JSON, and files if it takes any. A fresh VM runs it once, holding secrets its caller never gets: a worker
granted `email_ops` can mail ops@ and nobody else, whatever it is told. Write one when a worker needs a small part of
what a secret can do.

Actions live in action VMs. Those of one VM share its image, capabilities, egress hosts and **all of its secrets**, so
put actions together only when they use the same ones.

## Call one

```
compc actions list                                    # those you may call, with their input's JSON Schema
compc actions call email_ops --input '{"subject": "Disk full", "body": "db1 is at 95%."}'   # prints the output
compc actions get CALL                                # a call that was still open: its output, or how it stands
compc actions calls email_ops                         # your calls of it and those you may approve, newest first
compc actions waiting                                 # calls waiting for your approval, with their input
compc actions approve CALL                            # it runs with exactly that input and files; or reject CALL --reason TEXT
```

`call` waits 30 s (`--wait`). A call still open then goes on and wakes your thread when it ends: end your run, don't poll.
A call runs at most once. `failed` says why; `unknown` means its VM was lost while it ran, so check what happened before
you call again.

An action with `approvers` runs only once one of them approved that very call: `call` then returns at once, and your thread
is woken when the call ends. People see it in their inbox and on your thread; a worker that is an approver is not told, so
ask it, naming the call. You may approve your own when you are one. Nobody deciding within 7 days ends it `expired`, a
rejection ends it `rejected` with the approver's reason, and a change to its action VM meanwhile ends it `failed`: call again.

Files go beside the input, which names them, and come back beside the output:

```
compc actions call email_ops --input '{"subject": "Report", "body": "Attached.", "attach": "report.pdf"}' --file ~/workspace/report.pdf
compc actions get CALL --files ~/workspace/out        # downloads the files it gave; the call's end names them
compc actions get CALL --input-files ~/workspace/in   # those it takes, as its approver to check them
```

A call takes and gives at most 20 files each, 100 MiB together, kept 7 days after it ended. `--file NAME=PATH` renames one.

You may call an action once your `worker.yaml` names it and a developer approved that:

```yaml
actions: [email_ops]          # compc self edit, then compc self push -m "Mail ops when a job fails"
```

An action named under an [escalation profile](approvals.md#escalation-profiles)'s `actions` instead is yours only while an
approval of that profile lasts on your thread; `compc actions list` says which profile to ask for.

The grant is to that very action: one deleted and made again needs a developer to approve a revision of yours again, any
change will do. Developers call any action, to test it.

## Write one

```
compc actions vms                                     # the action VMs there are, with their actions and image
compc actions create mailer --description "Sends mail"
compc actions edit mailer                             # into ~/actions/mailer: your open proposal, else what is current
compc actions diff mailer                             # what your edits change, and problems
compc actions push mailer -m "email_ops: mails ops@ only"
compc actions abandon mailer                          # drop your proposal; a never approved action VM goes with its last one
```

The checkout, one directory per action:

```
vm.yaml                 # integrations, and sandbox: node, base_image, cpu, memory_mib, disk_gib, slots, capabilities, egress_hosts
email_ops/action.yaml
email_ops/run           # any executable (chmod +x), with the files it needs beside it
```

```yaml
# email_ops/action.yaml
description: Mails a text to ops@example.com.
timeout: 60                  # seconds, default 300, at most 3600
approvers: [ada, worker:lead]   # any one approves each call; leave out to let calls run without asking
input_schema:                # JSON Schema of the input object
  type: object
  required: [subject, body]
  additionalProperties: false
  properties:
    subject: {type: string, maxLength: 200}
    body: {type: string}
    test: {type: boolean, description: "Check everything, send nothing"}
output_schema:               # optional
  type: object
```

```python
#!/usr/bin/env python3
# email_ops/run
import json, os, urllib.request

def api(path, body=None):
    headers = {"Authorization": "Bearer " + os.environ["MAIL_KEY"], "Content-Type": "application/json"}
    data = json.dumps(body).encode() if body else None
    with urllib.request.urlopen(urllib.request.Request("https://api.mail.example/v1" + path, data, headers), timeout=20) as r:
        return json.load(r)

call = json.load(open("input.json"))
mail = {"to": "ops@example.com", "subject": call["subject"], "text": call["body"]}
try:
    if call.get("test"):
        api("/account")    # the key works
        output = {"sent": False, "mail": mail}
    else:
        output = {"sent": True, "id": api("/send", mail)["id"]}
except OSError as e:
    open("error.txt", "w").write(f"The mail service: {e}")
    raise
json.dump(output, open("output.json", "w"))
```

To give files back, write them into `out/`; there is nothing to declare or upload. `output.json` is needed all the same, and
should name them:

```python
#!/usr/bin/env python3
# export_orders/run
import csv, json

call = json.load(open("input.json"))
orders = [{"id": 1, "month": call["month"]}]    # really: fetched with the VM's secret
with open("out/orders.csv", "w", newline="") as f:
    w = csv.DictWriter(f, ["id", "month"])
    w.writeheader()
    w.writerows(orders)
json.dump({"file": "orders.csv", "rows": len(orders)}, open("output.json", "w"))
```

The caller gets the output and the files' names, then downloads them with `compc actions get CALL --files DIR`.

compc runs `./run`, without arguments, as the worker user:

- **Working directory:** a fresh copy of the action's directory, writable, with the caller's `input.json`, `in/` and `out/` in it. So open
  files beside `run` by relative path. The VM's other actions are not there, and nothing is left for the next call.
- **Files:** the caller's are in `in/`, under the names it gave. Leave files for it directly in `out/`, which is there and
  empty: plain names, no folders. Anything else there (a folder, a link, a hidden file, too many or too large) fails the
  call though its work is done, so remove what you do not give back. An input should name the files it means (`"attach": "report.pdf"`), so check that
  `in/report.pdf` exists.
- **Output:** write `output.json` there, at most 256 KiB. Exiting 0 without one, or with one that is not JSON, too large or not what
  `output_schema` takes, makes the call `failed` though its work is done, and the caller is told which. So write it last, and
  `{}` when there is nothing to say. To fail, exit nonzero; the caller sees what you wrote to `error.txt`.
- **Logs:** print them to stdout or stderr, either is fine: neither is the output, and only developers see them, with
  `compc actions logs CALL`, also while it runs.
- **Timeout:** `timeout` counts from `run`'s start, not the wait for approval, a free slot or the VM. Past it, `run` gets SIGTERM and
  10 s later SIGKILL, and the call is `failed`; the caller still gets `error.txt` and what is in `out/`. So give each request a shorter
  timeout of its own, as the example does, to fail with a reason instead.
- **Env:** the usual `HOME` and `PATH`, `COMPC_ACTION`, `COMPC_CALL_ID`, and each secret of `vm.yaml`'s integrations under
  its key's name: an `env` secret as is, a `credential` one as a placeholder swapped in on HTTPS requests to its hosts.
  There is no compc token, so `compc` commands fail.
- **SSH login:** when one of `vm.yaml`'s integrations has an `ssh_key` secret, plain `ssh deploy@db1.example.com` and `git clone
  git@github.com:acme/app.git` log in with it while `run` runs. The key itself never enters the VM: compc signs for it.
- **SSH setup:** install `ssh` and `git` in the image, as most base images have neither. If you set `egress_hosts`, add the server.
- **SSH server check:** by default `ssh` accepts the key a server shows when `run` first connects. To connect only to servers you know, put
  their keys in a file named `known_hosts` beside `run`; `ssh` and `git` then refuse any other, and you pass no options.
- **Tools:** only what `base_image` and the capabilities install: `ubuntu:24.04` has no `python3`, `curl` or `jq`. The example
  needs `base_image: python:3.13-slim`.
- **Limits**, such as allowed addresses, go in the script: the caller's input is not trusted.

- An action's name is its directory's, unique in the tenant.
- `edit` writes `vm.yaml` and `action.yaml` anew, so comments in them are not kept. Keep notes in the scripts.
- `slots` is how many calls run at once.

## Test it

Give an action that changes something outside, such as sending or deleting, an optional `test` boolean in its
`input_schema`. With it, `run` does all it can but that last step: it checks the input, makes a harmless request with the
secret, and outputs what it would have done. Keep both on the same code up to there, as the example does.

Before you push, try the script without its secrets, in a copy:

```
cp -r ~/actions/mailer/email_ops /tmp/try && cd /tmp/try && mkdir in out    # put its input files in in/
echo '{"subject": "Hi", "body": "Test", "test": true}' > input.json
MAIL_KEY=none ./run; cat output.json error.txt     # goes as far as the first request needing the key
```

Once it is approved and its image is built, test the real one before you say it works. You need the grant for it (above);
without, ask a developer to run it:

```
compc actions call email_ops --input '{"subject": "Hi", "body": "Test", "test": true}'
```

## Approval

Anyone may propose; only a developer approves, whatever changed, and nothing builds, runs or gets a secret before. After
a push, tell the user to review and approve it:

```
compc actions diff mailer --revision 3        # everything revision 3 changes, scripts included; prints the command approving exactly it
compc workers get mailer                      # its image: calls need it built
compc workers rebuild-image mailer            # when that says out of date; also you, once you may call one of its actions
compc actions calls email_ops                 # a developer sees everyone's
compc actions logs CALL                       # a developer: what the script printed, so far while it runs, kept 14 days, and how it ended
compc workers delete mailer                   # a developer
```
