# Requirement: maintenance windows from change requests

**Status: proposed.** Not built. When work starts on a change request,
the hosts it takes down should go into maintenance in the monitoring
system by themselves, and come out when the work ends. The person doing
the work has already said which CIs are touched and how badly, so they
shouldn't have to enter it a second time in Zabbix.

There are two parts, useful separately: a script in Zabbix that keeps
its maintenances in step with ngcdb (R1), and impact answers that know
about work in progress (R2).

## What exists today

- A change request lists the CIs it touches, each with its `outage`
  (`none`, `degraded`, `outage`), a planned window, and the times it
  was started and ended.
- `GET /api/v1/change-requests?status=in_progress` returns all of that,
  with each CI's name and type.
- `examples/zabbix` holds a webhook that reports problems and an
  optional Script item that resyncs them. Both run in Zabbix: the
  server has no Zabbix code and holds no Zabbix credentials.
- A host in maintenance isn't reported to ngcdb, because Zabbix pauses
  the action for suppressed problems.

## R1. A Script item that manages the maintenances

A second optional Script item in `examples/zabbix`, run every minute.
Each run reads the change requests in progress, reads the maintenances
it made earlier, and creates, updates or ends them until they match.
It keeps no state of its own, so a failed run is repaired by the next.

- **Start:** when the change request moves to in progress, not at its
  planned start. A change that slips must not silence a host nobody is
  working on.
- **End:** when the change request leaves in progress (succeeded, failed
  or cancelled), and at the latest at its planned end plus a grace
  period (a parameter, default 30 minutes). A forgotten change request
  can't mute a host for good. Work that overruns is extended by moving
  the planned end. A change request with no planned end, or already
  past it and the grace period, gets no maintenance, and the script
  says so.
- **Hosts:** the CIs on the change request whose outage is `degraded` or
  `outage`, matched to Zabbix hosts by name, ignoring case. CIs that are
  only affected through impact are left alone: an alert from something
  nobody listed is one worth seeing.
- **Type:** maintenance with data collection, so history continues.
- **Name:** `ngcdb CR-000123`. The script only ever changes maintenances
  with this prefix. The description holds the change request's title and
  a link to it.
- **Not matched:** CIs with no Zabbix host (an application, a service)
  are listed in the item's value, never guessed at. If no CI matches, no
  maintenance is made.
- **ngcdb unreachable:** the run changes nothing and the item fails.
  Existing maintenances still end at the time they were given.

It needs a read token for ngcdb, and a Zabbix API token whose user may
edit maintenances and has write access to the hosts.

### Limits to document

- **Delay.** Maintenance starts after the script's next run and Zabbix's
  own update, so a minute or two after the change request is started. A
  host rebooted straight away can still alert. The README should say to
  wait until Zabbix shows the maintenance.
- **Whole hosts only.** A host in maintenance is muted completely, even
  if the work is on one application, and an application listed without
  its host mutes nothing. Zabbix can limit a maintenance to problems with certain tags, so one application
  on a shared host (`ngcdb_service`) could follow later.

## R2. Work in progress counts in impact answers

R1 makes a gap worse. Say `db01` and `db02` are a redundant pair and
`db01` is taken down for a change. Its problem is suppressed, so ngcdb
isn't told. If `db02` then fails, ngcdb answers that the service is
degraded, when it is down.

CIs with outage `outage` on a change request in progress should
therefore count as down when a redundant group is checked, as reported
failures already do:

- `degraded` and `none` don't count.
- The answer says so: an entry in `assumed` for each one that changed
  it, naming the change request. This only adds fields to the `impact`
  contract.
- `changes=ignore` leaves them out, as `failures=ignore` does for
  reported failures.
- They stop counting when the change request leaves in progress. Whether
  they also stop some time after the planned end is open decision D3.
- Nothing is written to the CIs: ngcdb still keeps no up or down state.

R2 is generic. It helps with any monitoring system, and without R1.

## Out of scope

- ngcdb calling the Zabbix API, or storing its credentials.
- Creating maintenances when a change request is approved, for its
  planned window.
- Starting or ending a change request from Zabbix.
- Other monitoring systems. The API call the script makes is open to
  any of them.

## Open decisions

- D1: which token the script uses. A read token works today but reads
  everything; the narrow `report` scope could be allowed to list change
  requests, so one token serves all the Zabbix scripts.
- D2: how a maintenance ends: deleted, or its end time moved to now, so
  Zabbix keeps a record of it and someone cleans up old ones.
- D3: whether R2 stops counting a change request some time after its
  planned end, like R1, or only when it is closed.
- D4: whether `degraded` hosts go into maintenance by default, or only
  `outage`, with a parameter for the other.

## Done when

- [ ] R1: the script and its setup in `examples/zabbix/README.md`,
      tried against a real Zabbix: start, extend, end, cancel, an
      overrun past the grace period, a CI with no host, and ngcdb
      unreachable.
- [ ] R1: a maintenance made by hand is never changed.
- [ ] R2: impact answers count `outage` CIs of change requests in
      progress, with an integration test of a redundant pair, and the
      `impact` types, JSON Schema and example updated.
- [ ] R2: `changes=ignore` is documented in `impact/README.md`.
