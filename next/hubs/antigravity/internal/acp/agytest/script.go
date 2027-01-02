package agytest

// script is the fake agy. Refresh tokens containing "revoked" are refused, access tokens starting with "stale" are
// answered with 401, authorization codes starting with "bad" are not accepted and one starting with "hang" is never
// answered. A proxy on port 1 is dead, and hosts named "waf", "region", "refuse", "auth" and "slow" stand for exits
// that do not reach Google. Behind "unauthenticated" Google answers a proxy test with 401.
const script = `#!/usr/bin/env python3
import json, os, sys, threading, time, urllib.parse

me = os.path.abspath(sys.argv[0])
home = os.environ["HOME"]
proxy = os.environ.get("HTTPS_PROXY", "")
cli_dir = os.path.join(home, ".gemini", "antigravity-cli")
tok_path = os.path.join(cli_dir, "antigravity-oauth-token")
log_file = sys.argv[sys.argv.index("--log-file") + 1] if "--log-file" in sys.argv else ""
out_lock = threading.Lock()

def behavior():
    with open(me + ".behavior") as f:
        return json.load(f)

def token():
    try:
        with open(tok_path) as f:
            return json.load(f)["token"]
    except (OSError, ValueError, KeyError):
        return {}

def store(refresh, access, expiry, email):
    os.makedirs(cli_dir, exist_ok=True)
    doc = {"token": {"access_token": access, "token_type": "Bearer", "refresh_token": refresh, "expiry": expiry}, "auth_method": "consumer", "id_token_email": email}
    with open(tok_path + ".new", "w") as f:
        json.dump(doc, f)
    os.replace(tok_path + ".new", tok_path)

def note(kind, **more):
    entry = dict({"kind": kind, "pid": os.getpid(), "args": sys.argv[1:], "home": home, "proxy": proxy, "refresh": token().get("refresh_token", "")}, **more)
    with open(me + ".calls", "a") as f:
        f.write(json.dumps(entry) + "\n")
    gate = me + ".hold-" + kind.replace("/", "-")
    if os.path.exists(gate):
        open(gate + ".reached", "w").close()
        while os.path.exists(gate):
            time.sleep(0.005)

def log(line):
    if line:
        with open(log_file, "a") as f:
            f.write(line + "\n")

def in_hours(n):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + n * 3600))

def network_error():
    host = urllib.parse.urlparse(proxy)
    if proxy and host.port == 1:
        return 'Post "https://oauth2.googleapis.com/token": proxyconnect tcp: dial tcp %s:1: connect: connection refused' % host.hostname
    if host.hostname == "refuse":
        return 'Post "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist": no'
    if host.hostname == "auth":
        return 'Post "https://oauth2.googleapis.com/token": Proxy Authentication Required'
    if host.hostname == "slow":
        return 'Post "https://oauth2.googleapis.com/token": context deadline exceeded (Client.Timeout exceeded while awaiting headers)'
    if host.hostname == "waf":
        return "HTTP 403: <!DOCTYPE html><html><head><title>Access Denied</title></head></html>"
    if host.hostname == "region":
        return '{"error": {"code": 403, "details": [{"reason": "UNSUPPORTED_LOCATION"}]}} User location is not supported for the API use.'
    return ""

def sign_in():
    """Fetches an access token when the one on disk has expired. Returns why Google refused."""
    tok = token()
    if tok.get("access_token") and tok.get("expiry", "") > in_hours(0):
        return ""
    refresh = tok.get("refresh_token", "")
    note("refresh")
    if network_error():
        return "token refresh failed due to network error: " + network_error()
    if not refresh or "revoked" in refresh:
        return 'token refresh failed: oauth2: "invalid_grant" "Bad Request"'
    b = behavior()
    store(b["rotate"] or refresh, "at_fresh_" + str(len(refresh)) + "_" + str(os.getpid()), in_hours(1), b["email"])
    return ""

def cache_project():
    os.makedirs(os.path.join(cli_dir, "cache"), exist_ok=True)
    with open(os.path.join(cli_dir, "cache", "default_project_id.txt"), "w") as f:
        f.write(behavior()["project"] or "default-cli-project")

def usage():
    note("usage")
    if "--settings" in sys.argv:
        sys.exit('Error: --settings: unknown setting "telemetryEnabled"')
    b = behavior()
    def fail(text):
        print(json.dumps({"status": "ERROR", "error": text}))
        sys.exit(1)
    if token().get("refresh_token", "").endswith("antigravity_proxy_probe"):
        if urllib.parse.urlparse(proxy).hostname == "unauthenticated":
            fail("rpc error: code = Unauthenticated desc = Request had invalid authentication credentials")
        fail(network_error() or 'Eligibility check failed: Post "https://daily-cloudcode-pa.googleapis.com": oauth2: "invalid_grant" "Bad Request"')
    refused = sign_in()
    if refused:
        fail(refused)
    if b["usage_error"]:
        fail(b["usage_error"])
    if token()["access_token"].startswith("stale"):
        fail("rpc error: UNAUTHENTICATED: invalid authentication credentials")
    cache_project()
    print(b["usage"])

def login():
    note("login")
    b = behavior()
    if sys.platform.startswith("linux") and not sys.stdin.isatty():
        sys.exit("agy login needs a terminal")
    if b["login_error"] or network_error():
        sys.exit(b["login_error"] or network_error())
    state = "state-" + str(os.getpid())
    query = urllib.parse.urlencode({"client_id": "agy", "redirect_uri": "https://antigravity.google/oauth-callback", "response_type": "code", "state": state})
    print("\x1b[1mOpen this link in a browser to log in with Google:\x1b[0m\n\n  https://accounts.google.com/o/oauth2/auth?" + query + "\n\nThen paste the authorization code, or the full URL of the page you land on, and press Enter:", flush=True)
    code = sys.stdin.readline().strip()
    if code.startswith("hang"):
        time.sleep(60)
    if code.startswith("bad"):
        sys.exit("couldn't log in: token exchange failed: oauth2: \"invalid_grant\" \"Malformed auth code.\" " + code)
    store(b["rotate"] or "1//0gLogin-" + code, "at_login", in_hours(1), b["email"])
    note("exchanged", text=code)
    print("Logged in")

def send(obj):
    with out_lock:
        sys.stdout.write(json.dumps(dict(obj, jsonrpc="2.0")) + "\n")
        sys.stdout.flush()

def fail(mid, text):
    send({"id": mid, "error": {"code": -32000, "message": text}})

def new_session(mid, seq):
    note("session/new")
    refused = sign_in()
    b = behavior()
    log(refused or b["session_log"])
    if refused or b["session_error"]:
        fail(mid, b["session_error"] or "Authentication required")
        return
    cache_project()
    models = [{"value": m} for m in ("gemini-2.5-flash", "gemini-2.5-pro")]
    send({"id": mid, "result": {"sessionId": "sess_%d_%04d" % (os.getpid(), seq), "_meta": {"antigravity": {"tier": b["tier"]}},
        "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": models}]}})

def prompt(mid, params):
    text = "".join(p.get("text", "") for p in params["prompt"])
    note("prompt", text=text)
    b, tok = behavior(), token()
    log(b["prompt_log"])
    if tok.get("access_token", "").startswith("stale"):
        fail(mid, "UNAUTHENTICATED: invalid authentication credentials")
        return
    if b["prompt_error"] and not b["prompt_error_last"]:
        fail(mid, b["prompt_error"])
        return
    for piece in b["answer"] or []:
        piece = piece.replace("$AT", tok.get("access_token", "")).replace("$RT", tok.get("refresh_token", ""))
        send({"method": "session/update", "params": {"sessionId": params["sessionId"], "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": piece}}}})
    if b["prompt_error"]:
        fail(mid, b["prompt_error"])
        return
    send({"id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 11, "outputTokens": 7, "thoughtTokens": 3}}})

def serve():
    note("acp")
    seq = 0
    for line in sys.stdin:
        msg = json.loads(line)
        mid, method, params = msg.get("id"), msg.get("method", ""), msg.get("params") or {}
        if method == "initialize":
            note("initialize")
            send({"id": mid, "result": {"protocolVersion": 1, "_meta": {"antigravity": {"tier": True}}}})
        elif method == "session/new":
            seq += 1
            new_session(mid, seq)
        elif method == "session/prompt":
            threading.Thread(target=prompt, args=(mid, params), daemon=True).start()
        elif method and mid is not None:
            send({"id": mid, "result": {}})

if sys.argv[1:3] == ["-p", "/usage"]:
    usage()
elif "--login" in sys.argv:
    login()
else:
    serve()
`
