# stackinsight

Contribution statistics for OpenStack (`openstack/*` and `x/*` projects on
opendev): commits, lines of code, reviews, approvals and patch sets per
person, company and project, in a web dashboard with filters and charts.
It is a lightweight successor to [Stackalytics](https://opendev.org/x/stackalytics),
whose `default_data.json` it reuses to know who works for which company.

- **One Go binary**, no cgo: a collector and a web server sharing a SQLite
  database (WAL mode).
- **Anonymous Gerrit REST API** (review.opendev.org): no Gerrit account, no
  SSH, no git clones. Vote history is parsed from review messages, and
  co-authors from `Co-Authored-By:` trailers.
- **Affiliations** follow Stackalytics' rules (`internal/affiliation`):
  - a `default_data.json` profile decides, by date;
  - otherwise the email domain decides, longest suffix first;
  - otherwise `*independent`.

  `*robots` and CI accounts are excluded: Gerrit `SERVICE_USER`s, a list of
  usernames, and accounts whose messages are mostly build reports.

## What is counted

| Metric | Source |
|---|---|
| Commits | merged changes, dated at merge time, credited to the git author and each co-author |
| Lines of code | insertions + deletions of merged changes (each co-author gets the full count, as in Stackalytics) |
| Reviews | every Code-Review vote on every patch set, except on one's own change |
| Core reviews | the ±2 subset of reviews |
| Approvals | Workflow+1 votes |
| Patch sets | uploaded patch sets |
| Time to merge | median time from a change's creation (first patch set) to its merge, over merged changes, dated and credited like commits; rankings list the fastest first |

Only activity in Gerrit is counted. History before Gerrit (2010–2011) and
commits pushed without review are not. Bugs, mailing lists and translations
are not collected yet.

## Usage

```sh
go build ./cmd/stackinsight

# One collection cycle on a couple of small projects (seconds), then serve.
./stackinsight collect -once -prefixes x/whitebox,openstack/blazar-dashboard
./stackinsight serve            # http://127.0.0.1:8080

# Everything (the first backfill takes hours; incremental syncs keep running
# every 10 minutes meanwhile).
./stackinsight collect

./stackinsight affiliation someone@example.com 2024-06-01   # why this company?
./stackinsight rebuild          # recompute events after changing attribution code
./stackinsight backup -out copy.db
```

Every flag has an environment variable (`STACKINSIGHT_DB`,
`STACKINSIGHT_PREFIXES`, `STACKINSIGHT_DEFAULT_DATA`, ...). See
`stackinsight <command> -h`.

JSON API, with the same filters as the dashboard (`metric`, `release`,
`from`, `to`, `namespace`, `project`, `branch`, `company`, `person`):
`/api/v1/summary`, `/api/v1/top?by=company|person|project|release&limit=N`,
`/api/v1/timeline?bucket=day|week|month`, `/api/v1/changes?limit=N`.

## Layout

```
cmd/stackinsight/        subcommands
internal/gerrit/         REST client, review message and trailer parsers
internal/store/          SQLite schema and upserts
internal/affiliation/    default_data.json and attribution rules
internal/events/         raw data -> attributed events (rebuilt after each sync)
internal/collector/      projects, backfill (before: cursor), incremental sync
internal/metrics/        aggregate queries, cached per data version
internal/web/            dashboard (Go templates, htmx, ECharts) and JSON API
deploy/                  Docker, OpenTofu (OVHcloud) and Ansible
```

`go test ./...` covers the parsers (including recorded real Gerrit
responses in `testdata/`), the attribution rules (ported from Stackalytics'
tests and checked against the real `default_data.json` when a stackalytics
checkout sits next to this repository), backfill pagination against a fake
Gerrit, the metrics SQL and the HTTP handlers.

## Deployment (OVHcloud Public Cloud)

One instance runs everything: the `collector` and `web` containers, plus
nginx and certbot on the host. The database lives on the instance's local
disk in `/srv/stackinsight`. It can be rebuilt from Gerrit, so there is no
separate volume, and the only backups are daily copies against corruption.
Ansible needs no secrets: Gerrit is read anonymously and certbot registers
without an email.

### What you need

- OpenTofu >= 1.8, Ansible (ansible-core >= 2.15), rsync.
- The OVHcloud project **openrc** (region SBG7).
- A domain whose DNS you can edit.
- `TF_VAR_state_passphrase` (16+ characters), kept outside git. It
  encrypts the committed tofu state, and losing it means losing the state.

### Steps

```sh
# 1. Infrastructure
source ~/openrc-sbg7.sh
export TF_VAR_state_passphrase='...'
cd deploy/tofu
cp terraform.tfvars.example terraform.tfvars    # SSH key + admin CIDRs; commit it
tofu init && tofu plan -out plan.bin && tofu apply plan.bin
tofu output                                     # IPs for the DNS records
# commit terraform.tfvars, terraform.tfstate (encrypted), ../ansible/inventory/hosts.yml

# 2. DNS: create the A and AAAA records for your domain.

# 3. Deploy
cd ../ansible
ansible-galaxy collection install -r requirements.yml
$EDITOR group_vars/all.yml                       # stackinsight_domain
ansible-playbook site.yml
```

If DNS does not resolve to the instance yet, the playbook stops before
certbot and the site is served over HTTP. Run it again once DNS has
propagated. To deploy a code change later, run `ansible-playbook site.yml`
again: it syncs the source tree and rebuilds the image.

On the instance:

| Task | Command |
|---|---|
| Status | `cd /opt/stackinsight/src/deploy/docker && sudo docker compose ps` |
| Collector progress | `sudo docker compose logs -f collector` |
| Manual backup | `sudo systemctl start stackinsight-backup` |
| Certificate renewal check | `sudo certbot renew --dry-run` |

Sizing: `b3-8` (2 vCPU, 8 GB RAM, 50 GB disk) is the default. A first
measurement gives about 5 KB per change, so an estimated 4–5 GB for every
`openstack/` and `x/` change. Check `df -h /` after the first full backfill,
and move to `b3-16` if needed.
