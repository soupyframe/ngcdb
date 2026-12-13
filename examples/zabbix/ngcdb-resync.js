// SPDX-License-Identifier: AGPL-3.0-only
//
// Zabbix Script item: send ngcdb every open problem the webhook reports
// (PUT /api/failures/{source}), replacing what ngcdb holds for that
// source. Run it every few minutes so a recovery the webhook missed (a
// problem closed by hand, an alert that failed, a maintenance window) is
// cleared, and the problems still open are refreshed before their lease
// (24h by default) runs out. See README.md.
//
// Each open problem is named by the CI the webhook found for it (its
// impact_ci_id tag, with impact_on_id for a service on one host), else as
// the webhook would look it up: ngcdb_service on the host, the endpoint on
// the host's address and ngcdb_port, or the host's name.
//
// The item's value is a one-line summary: held, added, refreshed,
// cleared and unresolved counts.
//
// ECMAScript 5.1 (Duktape). The parameters are the JSON string `value`.

var NgcdbResync = {
    params: {},

    // empty reports whether a parameter is unset: missing, blank, or a
    // macro Zabbix could not resolve (the macro itself or "*UNKNOWN*").
    empty: function (v) {
        if (typeof v !== 'string') {
            return true;
        }
        v = v.trim();
        return v === '' || v === '*UNKNOWN*' || /^\{[A-Z$][A-Z0-9_.]*(\.[^}]*)?\}$/.test(v);
    },

    param: function (name) {
        var v = NgcdbResync.params[name];
        return NgcdbResync.empty(v) ? '' : v.trim();
    },

    // zabbix calls the Zabbix API and returns its result.
    zabbix: function (method, params) {
        var req = new HttpRequest();
        req.addHeader('Content-Type: application/json-rpc');
        var body = { jsonrpc: '2.0', method: method, params: params, id: 1 };
        if (NgcdbResync.param('zabbix_auth') === 'body') {
            body.auth = NgcdbResync.param('zabbix_token'); // Zabbix before 6.4
        } else {
            req.addHeader('Authorization: Bearer ' + NgcdbResync.param('zabbix_token'));
        }
        var resp = req.post(NgcdbResync.param('zabbix_url'), JSON.stringify(body));
        if (req.getStatus() !== 200) {
            throw 'Zabbix API ' + method + ': HTTP ' + req.getStatus();
        }
        var out = JSON.parse(resp);
        if (out.error) {
            throw 'Zabbix API ' + method + ': ' + out.error.message + ' ' + out.error.data;
        }
        return out.result;
    },

    // openProblems lists the open, unsuppressed trigger problems the
    // action reports (by problem_tag and problem_tag_value), with their
    // tags.
    openProblems: function () {
        var params = {
            output: ['eventid', 'objectid'],
            source: 0,
            object: 0,
            suppressed: false,
            selectTags: 'extend'
        };
        var tag = NgcdbResync.param('problem_tag');
        if (tag !== '') {
            var value = NgcdbResync.param('problem_tag_value');
            // operator 1: equals; 4: exists
            params.tags = [value !== '' ? { tag: tag, value: value, operator: 1 } : { tag: tag, operator: 4 }];
        }
        return NgcdbResync.zabbix('problem.get', params);
    },

    // hosts maps each event ID to its first host: {host, ip}.
    hosts: function (eventIds) {
        var out = {};
        if (eventIds.length === 0) {
            return out;
        }
        var events = NgcdbResync.zabbix('event.get', {
            output: ['eventid'],
            eventids: eventIds,
            selectHosts: ['hostid', 'host']
        });
        var hostIds = [];
        for (var i = 0; i < events.length; i++) {
            var h = events[i].hosts && events[i].hosts[0];
            if (h) {
                out[events[i].eventid] = { hostid: h.hostid, host: h.host, ip: '' };
                hostIds.push(h.hostid);
            }
        }
        if (hostIds.length === 0) {
            return out;
        }
        var hosts = NgcdbResync.zabbix('host.get', {
            output: ['hostid'],
            hostids: hostIds,
            selectInterfaces: ['ip', 'main', 'type']
        });
        var ips = {};
        for (var j = 0; j < hosts.length; j++) {
            var best = null;
            var ifs = hosts[j].interfaces || [];
            for (var k = 0; k < ifs.length; k++) {
                // The main interface, the agent's (type 1) first: {HOST.IP}.
                if (ifs[k].main === '1' && (best === null || ifs[k].type === '1')) {
                    best = ifs[k];
                }
            }
            ips[hosts[j].hostid] = best ? best.ip : '';
        }
        for (var e in out) {
            if (out.hasOwnProperty(e)) {
                out[e].ip = ips[out[e].hostid] || '';
            }
        }
        return out;
    },

    tagValue: function (tags, name) {
        for (var i = 0; i < (tags || []).length; i++) {
            if (tags[i].tag === name) {
                return tags[i].value;
            }
        }
        return '';
    },

    // entry names one problem's CI for ngcdb, or returns null when there
    // is nothing to name it by.
    entry: function (p, host) {
        var prefix = NgcdbResync.param('tag_prefix') || 'impact_';
        var e = { ref: p.eventid };
        var ciId = NgcdbResync.tagValue(p.tags, prefix + 'ci_id');
        var onId = NgcdbResync.tagValue(p.tags, prefix + 'on_id');
        var service = NgcdbResync.tagValue(p.tags, 'ngcdb_service');
        // A service without impact_on_id was tagged by an older webhook,
        // with the host's CI: look it up again rather than report the host.
        if (/^[0-9a-fA-F-]{36}$/.test(ciId) && (service === '' || onId !== '')) {
            e.ci = ciId;
            if (onId !== '') {
                e.on = { ci: onId };
            }
            return e;
        }
        if (!host) {
            return null;
        }
        var type = NgcdbResync.tagValue(p.tags, 'ngcdb_type');
        if (service !== '') {
            e.name = service;
            e.on = { name: host.host };
            if (type !== '') {
                e.on.type = type;
            }
            return e;
        }
        var port = NgcdbResync.tagValue(p.tags, 'ngcdb_port');
        if (port !== '' && host.ip !== '') {
            e.address = host.ip;
            e.type = type !== '' ? type : 'endpoint';
            e.match = { port: /^\d+$/.test(port) ? parseInt(port, 10) : port };
        } else {
            e.name = host.host;
            if (type !== '') {
                e.type = type;
            }
        }
        return e;
    },

    run: function () {
        var problems = NgcdbResync.openProblems();
        var ids = [];
        for (var i = 0; i < problems.length; i++) {
            ids.push(problems[i].eventid);
        }
        var hosts = NgcdbResync.hosts(ids);
        var down = [];
        var unnamed = 0;
        for (var j = 0; j < problems.length; j++) {
            var e = NgcdbResync.entry(problems[j], hosts[problems[j].eventid]);
            if (e) {
                down.push(e);
            } else {
                unnamed++;
            }
        }

        var req = new HttpRequest();
        req.addHeader('Content-Type: application/json');
        req.addHeader('Authorization: Bearer ' + NgcdbResync.param('ngcdb_token'));
        var url = NgcdbResync.param('ngcdb_url').replace(/\/+$/, '') + '/api/v1/failures/' +
            encodeURIComponent(NgcdbResync.param('ngcdb_source'));
        var resp = req.put(url, JSON.stringify({ down: down }));
        if (req.getStatus() !== 200) {
            throw 'ngcdb answered HTTP ' + req.getStatus() + ': ' + resp;
        }
        var out = JSON.parse(resp);
        var unresolved = unnamed;
        for (var k = 0; k < out.down.length; k++) {
            if (!out.down[k].ci) {
                unresolved++;
                Zabbix.log(4, '[ngcdb resync] not held: event ' + out.down[k].ref + ' (' + out.down[k].reason + ')');
            }
        }
        return 'held=' + out.held + ' added=' + out.counts.added + ' refreshed=' + out.counts.refreshed +
            ' cleared=' + out.counts.cleared + ' unresolved=' + unresolved;
    }
};

try {
    NgcdbResync.params = JSON.parse(value);
    var missing = [];
    var required = ['zabbix_url', 'zabbix_token', 'ngcdb_url', 'ngcdb_token', 'ngcdb_source'];
    for (var i = 0; i < required.length; i++) {
        if (NgcdbResync.param(required[i]) === '') {
            missing.push(required[i]);
        }
    }
    if (missing.length > 0) {
        throw 'set the parameter(s) ' + missing.join(', ');
    }
    return NgcdbResync.run();
} catch (error) {
    Zabbix.log(3, '[ngcdb resync] failed: ' + error);
    throw 'ngcdb resync failed: ' + error;
}
