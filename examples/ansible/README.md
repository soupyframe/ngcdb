# Ansible with zero host_vars

This playbook gets every variable from ngcdb (MVP success criterion 2). There is no
`host_vars/` and no `group_vars/` directory: hosts and groups come from CIs, and variables from
[config contexts](contexts/) merged per host, plus each CI's intended attributes.

| File | What it is |
|---|---|
| `inventory.ngcdb.yml` | The whole inventory: the `ngcdb.cmdb.inventory` plugin, with the cache on |
| `contexts/*.yaml` | Config contexts: global defaults, per environment, per role, per tag |
| `seed.sh` | Applies the infra schema pack and the contexts, and creates five example hosts, two certificates with `secured_by` edges from the hosts that serve them, a `shop` service with its two applications (`deployed_on` and `depends_on` edges), a few installed packages (`packages.ingest.yaml`, sent with `ngcdbctl ingest`), plus a per-host override (what used to be `host_vars/app01.yml`) |
| `site.yml`, `templates/` | Renders chrony, motd, sshd, nginx and PostgreSQL settings to `out/<host>/` |
| `certificates.yml` | Lists the certificate CIs (not hosts) with the `ngcdb.cmdb.cis` lookup, with where each should be deployed (its `secures` links), and finds the ones each web server serves from its own `ngcdb.relationships` hostvar |
| `packages.yml` | Finds the hosts with an old openssl with the `ngcdb.cmdb.packages` lookup (rpm/dpkg version order), puts them in a group, and reads each one's own packages by its `ngcdb.id` |

The global context sets `ansible_connection: local`, so the playbook only writes files on the
control node; nothing logs in anywhere.

## Run it

You need a running ngcdb (see the top-level README: `docker compose -f deploy/docker-compose.yml up -d`),
Go (for `ngcdbctl`), `curl` and `ansible-core` 2.15 or later (Linux, macOS or WSL).

```bash
export NGCDB_URL=http://localhost:8080 NGCDB_TOKEN=<a write token>
./seed.sh
ansible-galaxy collection install -p ./collections ../../ansible
ansible-inventory --graph
ansible-playbook site.yml
cat out/app01/nginx.conf
ansible-playbook certificates.yml
ansible-playbook packages.yml
```

`seed.sh` is safe to re-run. The playbook only needs a `read` token.

## What to look at

- `ansible-inventory --host app01` shows the merged variables. `app01` is in `prod`, has role
  `web` and the tag `pci`, so `ntp.servers` comes from `env-prod`, `log_level` from `tag-pci`
  (weight 10), and `nginx.worker_processes: 8` from the per-host `host-app01` context.
- `hv-01` is a `server` CI with role `hypervisor`, so it is in the `role_hypervisor` group and
  gets the `pve` variables from the `role-hypervisor` context. A bare-metal server with another
  role is the same type, in its own role group.
- `GET /api/cis/<id>/config` shows the same variables with the context behind each value:

  ```bash
  curl -s -H "Authorization: Bearer $NGCDB_TOKEN" "$NGCDB_URL/api/cis/<app01 id>/config"
  ```

- `environment` is a reserved name in Ansible (a play keyword), so the plugin exposes that
  attribute as `ngcdb_environment`; the groups are still `environment_prod` and `environment_lab`.
- Stop ngcdb and run the playbook again: the inventory comes from the cache. Once the cache has
  expired (`cache_timeout: 60`), the plugin warns and still uses the last good inventory.
- Add a field to the `vm` type in `schema-packs/infra/vm.yaml`, run `ngcdbctl schema apply`, set
  it on a CI, and it is in the hostvars on the next run, with no restart.
