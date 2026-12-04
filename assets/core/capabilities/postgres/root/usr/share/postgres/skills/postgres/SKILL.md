---
name: postgres
description: PostgreSQL runs in this VM as a service. Load when a task needs a database server, psql, or a DATABASE_URL for tests.
---

# postgres

A server runs on `127.0.0.1:5432` whenever this capability is installed: the VM starts it at boot and restarts it if it
exits. You are `worker`, its superuser, with trust auth, and your database `worker` exists, so libpq tools need no flags
(they use the socket in `/run/postgresql`). Every run has `DATABASE_URL=postgresql://worker@127.0.0.1:5432/worker`:

```
psql -c 'select 1'
createdb app                     # postgresql://worker@127.0.0.1:5432/app, psql app
sandbox-agent services status    # is it up
```

- Never start, stop or restart it yourself (no `pg_ctl`, no `postgres`): it is not yours, and a second server cannot
  take the port.
- Data is in `/var/lib/postgresql/data`: it survives across runs and restarts of this VM, and is gone with the VM. To
  keep a database past it, dump it into `~/workspace` (`pg_dump -Fc app > ~/workspace/app.dump`).
- Log: `/var/log/sandbox-services/postgres.log`.
