// desktop_auth.js
//
// njs helper used by the in-pod nginx to decide where a desktop proxy request
// should be sent. It locally verifies the ClawManager instance-access JWT
// (HS256, same secret as the Go control plane) and returns a proxy_pass target:
//
//   "deny"                     -> token missing/invalid/expired/mismatched
//   "https://<host:port>"      -> direct connection to the instance Service
//                                 (taken from the token's "upstream" claim)
//   "http://127.0.0.1:9001"    -> fall back to the in-process control-plane
//                                 proxy (gray rollout / legacy tokens without
//                                 an "upstream" claim)
//
// The function runs in the main request context (js_set), so query args and
// cookies of the original request are available.

var crypto = require('crypto');

var CONTROL_PLANE_FALLBACK = 'http://127.0.0.1:9001';
var DENY = 'deny';

function secret() {
    var dedicated = process.env.INSTANCE_ACCESS_TOKEN_SECRET;
    var base = process.env.JWT_SECRET || '';
    var backup = (process.env.SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID || '').trim();
    var activation = process.env.SYSTEM_BACKUP_TRIAL_RUNTIME_ACTIVATION_SHA256 || '';
    if (dedicated || !base || !backup || !/^[a-f0-9]{64}$/.test(activation)) {
        return dedicated || base;
    }
    // Match ActivatedRuntimeJWTSecret in the Go process. Its environment
    // changes after admission and cannot change the sibling nginx workers.
    return crypto.createHmac('sha256', base)
        .update('clawmanager.trial-runtime-jwt.v1:' + backup + ':' + activation)
        .digest('hex');
}

// Normalize base64url / base64 to pad-less standard base64 for comparison.
function toStdB64NoPad(s) {
    return String(s).replace(/-/g, '+').replace(/_/g, '/').replace(/=+$/, '');
}

function b64urlToString(s) {
    var std = String(s).replace(/-/g, '+').replace(/_/g, '/');
    while (std.length % 4 !== 0) {
        std += '=';
    }
    return Buffer.from(std, 'base64').toString();
}

function requestInstanceID(r) {
    return r.variables.inst_id || r.variables.runtime_inst_id || '';
}

function readCookieTokens(r) {
    var cookie = r.headersIn['Cookie'];
    if (!cookie) {
        return [];
    }

    var instanceID = requestInstanceID(r);
    if (!instanceID) {
        return [];
    }
    var name = 'instance_access_' + instanceID;
    var parts = cookie.split(';');
    var tokens = [];
    for (var i = 0; i < parts.length; i++) {
        var kv = parts[i].trim();
        var eq = kv.indexOf('=');
        if (eq > 0 && kv.substring(0, eq) === name) {
            tokens.push(kv.substring(eq + 1));
        }
    }
    return tokens;
}

function readQueryToken(r) {
    if (r.args && r.args.token) {
        return r.args.token;
    }
    return '';
}

function validateTokenCandidate(r, token, key, allowExpired) {
    if (!token) {
        return null;
    }

    var segments = token.split('.');
    if (segments.length !== 3) {
        return null;
    }

    var signingInput = segments[0] + '.' + segments[1];
    var expected = crypto.createHmac('sha256', key).update(signingInput).digest('base64');
    if (toStdB64NoPad(expected) !== toStdB64NoPad(segments[2])) {
        return null;
    }

    var payload;
    try {
        payload = JSON.parse(b64urlToString(segments[1]));
    } catch (e) {
        return null;
    }

    if (payload.token_type !== 'instance_access') {
        return null;
    }

    if (!allowExpired && payload.exp && (Date.now() / 1000) >= Number(payload.exp)) {
        return null;
    }

    var instanceID = requestInstanceID(r);
    if (!instanceID || String(payload.instance_id) !== String(instanceID)) {
        return null;
    }

    return { token: token, payload: payload };
}

function selectValidToken(r, key) {
    // Prefer a fresh query capability so it can replace an expired cookie on a
    // dedicated runtime origin. Fall back to the cookie when `token` belongs
    // to the runtime application rather than ClawManager.
    var query = validateTokenCandidate(r, readQueryToken(r), key, false);
    if (query) {
        return query;
    }
    var cookieTokens = readCookieTokens(r);
    for (var i = 0; i < cookieTokens.length; i++) {
        var cookie = validateTokenCandidate(r, cookieTokens[i], key, false);
        if (cookie) {
            return cookie;
        }
    }
    return null;
}

function resolveTarget(r) {
    var key = secret();
    if (!key) {
        r.error('desktop_auth: missing JWT secret in environment');
        return DENY;
    }

    var selected = selectValidToken(r, key);
    if (!selected) {
        return DENY;
    }

    if (selected.payload.upstream) {
        return 'https://' + selected.payload.upstream;
    }

    return CONTROL_PLANE_FALLBACK;
}

// cleanUri returns the original request URI (path + query) with only the
// ClawManager instance-access JWT stripped. Runtime apps such as Hermes may use
// their own "token" query parameter for websocket/session auth; when the
// ClawManager token came from the HttpOnly cookie, that runtime token must be
// preserved and forwarded to the upstream gateway.
function cleanUri(r) {
    var uri = r.variables.request_uri || r.uri || '/';
    var q = uri.indexOf('?');
    if (q < 0) {
        return uri;
    }

    var queryToken = readQueryToken(r);
    if (!queryToken) {
        return uri;
    }
    var key = secret();
    // Strip any correctly signed ClawManager capability, including an expired
    // one. A non-ClawManager `token` remains available to the runtime app.
    if (!key || !validateTokenCandidate(r, queryToken, key, true)) {
        return uri;
    }

    var path = uri.substring(0, q);
    var query = uri.substring(q + 1);
    var parts = query.split('&');
    var kept = [];
    for (var i = 0; i < parts.length; i++) {
        if (parts[i] === '') {
            continue;
        }
        var eq = parts[i].indexOf('=');
        var name = eq < 0 ? parts[i] : parts[i].substring(0, eq);
        var value = eq < 0 ? '' : parts[i].substring(eq + 1);
        if (name === 'token' && queryValueEquals(value, queryToken)) {
            continue;
        }
        kept.push(parts[i]);
    }

    if (kept.length === 0) {
        return path;
    }
    return path + '?' + kept.join('&');
}

function queryValueEquals(rawValue, expected) {
    if (rawValue === expected) {
        return true;
    }
    try {
        return decodeURIComponent(rawValue.replace(/\+/g, ' ')) === expected;
    } catch (e) {
        return false;
    }
}

export default { resolveTarget, cleanUri };
