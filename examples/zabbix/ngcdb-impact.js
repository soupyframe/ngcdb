// SPDX-License-Identifier: AGPL-3.0-only
//
// Zabbix webhook media type script: when a problem opens, ask ngcdb what it
// impacts and return the answer as event tags. Turn on "Process tags" on
// the media type. See README.md for the parameters.
//
// With ngcdb_source set it also tells ngcdb the problem's host is down
// (POST /api/failures/{source}, which answers with the impact) and, on
// recovery, that it is up again, so the next failure's answer counts it:
// the second node of a pair takes the pair down. ngcdb keeps no history
// of these. Without ngcdb_source it only asks (GET /api/impact).
//
// An event with an ngcdb_service tag (a service stopped, not the host)
// reports the application known by that service name on the problem's
// host as down on that host only.
//
// Repeat the action's operation (steps 1 - 0, every hour or so) to keep
// the report held while the problem lasts: an event that already has the
// CI's ID (the ci_id parameter, {EVENT.TAGS.impact_ci_id}) only refreshes
// its report by that ID and adds no tags. Recovery clears it; a recovery
// that never arrives expires with the lease.
//
// Zabbix runs webhooks in Duktape (ECMAScript 5.1): no let, const, arrow
// functions or template strings. The script body runs with the media
// type's parameters as the JSON string `value`.

var NgcdbImpact = {
    params: {},

    // empty reports whether a parameter is unset: missing, blank, or a
    // macro Zabbix could not resolve. Depending on the version and macro
    // it then passes the macro itself ("{EVENT.TAGS.x}") or "*UNKNOWN*".
    empty: function (v) {
        if (typeof v !== 'string') {
            return true;
        }
        v = v.trim();
        return v === '' || v === '*UNKNOWN*' || /^\{[A-Z][A-Z0-9_.]*(\.[^}]*)?\}$/.test(v);
    },

    param: function (name) {
        var v = NgcdbImpact.params[name];
        return NgcdbImpact.empty(v) ? '' : v.trim();
    },

    prefix: function () {
        return NgcdbImpact.param('tag_prefix') || 'impact_';
    },

    // clip keeps a tag value within Zabbix's 255 characters.
    clip: function (s) {
        s = String(s);
        return s.length <= 255 ? s : s.substring(0, 252) + '...';
    },

    // call sends a request to ngcdb and returns {status, body}. Network
    // failures, server errors and refused tokens throw, so Zabbix retries
    // the alert; 404, 409 and 422 are answers.
    call: function (method, path, body) {
        var url = NgcdbImpact.param('ngcdb_url').replace(/\/+$/, '') + path;
        var req = new HttpRequest();
        req.addHeader('Accept: application/json');
        req.addHeader('Authorization: Bearer ' + NgcdbImpact.param('ngcdb_token'));
        if (NgcdbImpact.param('http_proxy') !== '') {
            req.setProxy(NgcdbImpact.param('http_proxy'));
        }
        Zabbix.log(4, '[ngcdb impact] ' + method + ' ' + url);
        var resp;
        if (method === 'POST') {
            req.addHeader('Content-Type: application/json');
            resp = req.post(url, JSON.stringify(body));
        } else {
            resp = req.get(url);
        }
        var status = req.getStatus();
        if (status >= 500 || status === 0 || status === 401 || status === 403) {
            throw 'ngcdb answered HTTP ' + status + ': ' + resp;
        }
        try {
            return { status: status, body: JSON.parse(resp) };
        } catch (e) {
            throw 'ngcdb answered HTTP ' + status + ' with a body that is not JSON';
        }
    },

    query: function (q) {
        var parts = [];
        for (var k in q) {
            if (q.hasOwnProperty(k) && q[k] !== '') {
                parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(q[k]));
            }
        }
        return parts.join('&');
    },

    // serviceNames lists the names to try for the problem's service: as
    // the event has it, and without a systemd unit's ".service".
    serviceNames: function () {
        var name = NgcdbImpact.param('ngcdb_service');
        if (name === '') {
            return [];
        }
        var bare = name.replace(/\.service$/, '');
        return bare !== name && bare !== '' ? [name, bare] : [name];
    },

    // locators lists the ways the problem's host can be named, most
    // precise first, as GET /api/impact parameters. For a service on the
    // host, each names the service on the host so named.
    locators: function () {
        var services = NgcdbImpact.serviceNames();
        if (services.length === 0) {
            return NgcdbImpact.hostLocators();
        }
        var hosts = NgcdbImpact.hostLocators();
        var out = [];
        for (var h = 0; h < hosts.length; h++) {
            for (var s = 0; s < services.length; s++) {
                var loc = { name: services[s] };
                for (var k in hosts[h]) {
                    if (hosts[h].hasOwnProperty(k)) {
                        loc['on.' + k] = hosts[h][k];
                    }
                }
                out.push(loc);
            }
        }
        return out;
    },

    hostLocators: function () {
        var host = NgcdbImpact.param('host');
        var ip = NgcdbImpact.param('host_ip');
        var type = NgcdbImpact.param('ngcdb_type');
        var port = NgcdbImpact.param('ngcdb_service') === '' ? NgcdbImpact.param('ngcdb_port') : '';
        var out = [];
        if (port !== '' && ip !== '') {
            // A service check: the endpoint on the host's address and port.
            out.push({ address: ip, type: type !== '' ? type : 'endpoint', 'match.port': port });
        } else {
            if (host !== '') {
                out.push({ name: host, type: type });
            }
            if (ip !== '') {
                out.push({ address: ip, type: type });
            }
        }
        if (out.length === 0) {
            throw 'no host or host_ip to look up';
        }
        return out;
    },

    // entry turns a locator into a failure entry for POST /api/failures.
    entry: function (loc, ref) {
        var e = { ref: ref };
        for (var k in loc) {
            if (!loc.hasOwnProperty(k) || loc[k] === '') {
                continue;
            }
            if (k.indexOf('on.') === 0) {
                e.on = e.on || {};
                e.on[k.substring(3)] = loc[k];
            } else if (k.indexOf('match.') === 0) {
                e.match = e.match || {};
                var v = loc[k];
                e.match[k.substring(6)] = /^-?\d+$/.test(v) ? parseInt(v, 10) : v;
            } else {
                e[k] = loc[k];
            }
        }
        return e;
    },

    // ask tries each locator with GET /api/impact and returns the first
    // answer that found a CI, as {status, body, error}.
    ask: function () {
        var locs = NgcdbImpact.locators();
        var res = null;
        for (var i = 0; i < locs.length; i++) {
            res = NgcdbImpact.call('GET', '/api/v1/impact?' + NgcdbImpact.query(locs[i]));
            if (res.status !== 404) {
                break;
            }
        }
        if (res.status === 200) {
            return { answer: res.body };
        }
        return { error: NgcdbImpact.errorText(res.body, 'HTTP ' + res.status) };
    },

    // report tells ngcdb the host is down, trying each locator until one
    // finds the CI, and returns the impact answer that comes back.
    report: function (source, ref) {
        var locs = NgcdbImpact.locators();
        var last = null;
        for (var i = 0; i < locs.length; i++) {
            var res = NgcdbImpact.call('POST', '/api/v1/failures/' + encodeURIComponent(source),
                { down: [NgcdbImpact.entry(locs[i], ref)] });
            if (res.status !== 200) {
                return { error: NgcdbImpact.errorText(res.body, 'HTTP ' + res.status) };
            }
            var d = res.body.down[0];
            if (d.ci && res.body.impact) {
                return { answer: res.body.impact };
            }
            if (d.ci && res.body.storm) {
                // Too many problems opening at once: held, but no answer.
                return { storm: res.body.storm, ci: d.ci, on: d.on };
            }
            // Keep the answer that found the most (the host, if not the
            // service on it).
            if (last === null || !last.on || d.on) {
                last = d;
            }
            if (d.reason !== 'no_ci') {
                break; // several candidates: another locator won't help
            }
        }
        var msg = last.reason === 'ambiguous' ? 'several CIs match; narrow with type' : 'no CI matches';
        if (last.on) {
            msg = last.reason === 'ambiguous' ? 'several CIs match' : 'no CI matches';
            msg += ' ' + NgcdbImpact.param('ngcdb_service') + ' on ' + last.on.type + '/' + last.on.name;
        }
        return { error: NgcdbImpact.errorText({ error: msg + ' (' + last.reason + ')', details: last.candidates }, msg) };
    },

    errorText: function (body, fallback) {
        var msg = body && body.error ? body.error : fallback;
        if (body && body.details && body.details.length > 0) {
            msg += ': ' + body.details.join(', ');
        }
        return msg;
    },

    // perServiceTags reports whether each named CI also gets a tag of its
    // own (per_service_tags; on unless "0", "false", "no" or "off").
    perServiceTags: function () {
        return !/^(0|false|no|off)$/i.test(NgcdbImpact.param('per_service_tags'));
    },

    // tags turns an impact answer into event tags.
    tags: function (answer) {
        var prefix = NgcdbImpact.prefix();
        var maxNamed = parseInt(NgcdbImpact.param('max_named') || '10', 10);
        var perService = NgcdbImpact.perServiceTags();
        var s = answer.summary;
        var out = {};
        var start = answer.start[0];
        out[prefix + 'ci'] = NgcdbImpact.clip(start.type + '/' + start.name);
        out[prefix + 'ci_id'] = start.id;
        // A service on one host: the resync needs the host too, or it
        // would report the whole application.
        var members = answer.members || [];
        for (var m = 0; m < members.length; m++) {
            if (members[m].ci.id === start.id) {
                out[prefix + 'on'] = NgcdbImpact.clip(members[m].on.type + '/' + members[m].on.name);
                out[prefix + 'on_id'] = members[m].on.id;
                break;
            }
        }
        out[prefix + 'total'] = String(s.total);
        out[prefix + 'full'] = String(s.full);
        out[prefix + 'degraded'] = String(s.degraded);
        if (s.owners.length > 0) {
            out[prefix + 'owners'] = NgcdbImpact.clip(s.owners.join(', '));
        }
        // One tag per named type (impact_service: "billing, payments
        // (degraded)"): a tag name holds one value, and "contains" filters
        // on the value still pick out a single service.
        var byType = {};
        var named = s.named || [];
        for (var i = 0; i < named.length && i < maxNamed; i++) {
            var n = named[i];
            var mode = n.already_down ? 'already down' : (n.impact === 'full' ? 'full' : 'degraded');
            (byType[n.type] = byType[n.type] || []).push(mode === 'full' ? n.name : n.name + ' (' + mode + ')');
            if (perService) {
                // impact_service:Proof = degraded: the name in the tag
                // name, so a Zabbix service matches it exactly (a tag
                // name holds one value per event).
                out[NgcdbImpact.clip(prefix + n.type + ':' + n.name)] = mode;
            }
        }
        if (named.length > maxNamed) {
            out[prefix + 'named_truncated'] = String(named.length - maxNamed) + ' more';
        }
        for (var t in byType) {
            if (byType.hasOwnProperty(t)) {
                out[prefix + t] = NgcdbImpact.clip(byType[t].join(', '));
            }
        }
        // The earlier failures this answer counted (the other node of a
        // pair), so the event says why it is worse than this host alone.
        var assumed = answer.assumed || [];
        if (assumed.length > 0) {
            var names = [];
            for (var j = 0; j < assumed.length; j++) {
                names.push(assumed[j].ci.name + (assumed[j].on ? ' on ' + assumed[j].on.name : ''));
            }
            out[prefix + 'with'] = NgcdbImpact.clip(names.join(', '));
        }
        return out;
    }
};

try {
    NgcdbImpact.params = JSON.parse(value);
    var result = { tags: {} };
    if (NgcdbImpact.param('ngcdb_url') === '' || NgcdbImpact.param('ngcdb_token') === '') {
        throw 'set the ngcdb_url and ngcdb_token parameters';
    }
    var source = NgcdbImpact.param('ngcdb_source');
    var eventId = NgcdbImpact.param('event_id');
    if (source !== '' && eventId === '') {
        throw 'set event_id to {EVENT.ID} to report failures';
    }
    // Only trigger events (event_source 0, or unset).
    var fromTrigger = NgcdbImpact.param('event_source') === '' || NgcdbImpact.param('event_source') === '0';
    var problem = NgcdbImpact.param('event_value') === '1';
    var knownId = NgcdbImpact.param('ci_id');
    if (fromTrigger && problem && source !== '' && /^[0-9a-fA-F-]{36}$/.test(knownId)) {
        // A repeated step: the first one found the CI and tagged the
        // event. Refresh the report by ID; the tags stay as they were.
        var again = { ref: eventId, ci: knownId };
        var onId = NgcdbImpact.param('on_id');
        if (/^[0-9a-fA-F-]{36}$/.test(onId)) {
            again.on = { ci: onId };
        } else if (NgcdbImpact.param('ngcdb_service') !== '') {
            // A service tagged by an older webhook, without the host:
            // look it up again rather than report the whole application.
            again = null;
        }
        if (again !== null) {
            NgcdbImpact.call('POST', '/api/v1/failures/' + encodeURIComponent(source), { down: [again] });
            return JSON.stringify(result);
        }
    }
    if (fromTrigger && problem) {
        var got = source !== '' ? NgcdbImpact.report(source, eventId) : NgcdbImpact.ask();
        if (got.answer) {
            result.tags = NgcdbImpact.tags(got.answer);
        } else if (got.storm) {
            var pre = NgcdbImpact.prefix();
            result.tags[pre + 'ci'] = NgcdbImpact.clip(got.ci.type + '/' + got.ci.name);
            result.tags[pre + 'ci_id'] = got.ci.id;
            if (got.on) {
                result.tags[pre + 'on'] = NgcdbImpact.clip(got.on.type + '/' + got.on.name);
                result.tags[pre + 'on_id'] = got.on.id;
            }
            result.tags[pre + 'storm'] = got.storm.reports_last_minute + ' problems in the last minute (limit '
                + got.storm.limit + '); impact not worked out';
        } else {
            // Not in ngcdb (404), several candidates (409) or a bad
            // question (422): say so on the event instead of failing.
            result.tags[NgcdbImpact.prefix() + 'error'] = NgcdbImpact.clip(got.error);
        }
    } else if (fromTrigger && source !== '') {
        // Recovery: the problem's report goes, whatever CI it named.
        // {EVENT.ID} is the problem's ID in recovery operations too.
        NgcdbImpact.call('POST', '/api/v1/failures/' + encodeURIComponent(source), { down: [], up: [{ ref: eventId }] });
    }
    return JSON.stringify(result);
} catch (error) {
    Zabbix.log(3, '[ngcdb impact] failed: ' + error);
    throw 'ngcdb impact failed: ' + error;
}
