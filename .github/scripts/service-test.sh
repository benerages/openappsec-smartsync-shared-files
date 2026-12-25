#!/bin/sh
# Write, read, list and let files expire, through the API that the agent and SmartSync use.
#   service-test.sh <image of this repository>
set -eu
image=$1
name=openappsec-service-$$
clean() {
  docker rm -f -v "$name-storage" "$name-small" >/dev/null 2>&1 || true
  docker network rm "$name" >/dev/null 2>&1 || true
}
trap clean EXIT
trap 'exit 1' INT TERM

docker network create --internal "$name" >/dev/null
docker run -d --name "$name-storage" --network "$name" --network-alias storage \
  -e FILESYSTEM_DB_TTL=5s --tmpfs /db:mode=1777 "$image" >/dev/null
docker run -d --name "$name-small" --network "$name" --network-alias small --tmpfs /db:mode=1777,size=256k "$image" >/dev/null
docker run --rm -i --network "$name" python:3-alpine python - <<'EOF' || { docker logs "$name-storage" 2>&1 | tail -n 20; exit 1; }
import json, sys, time, urllib.error, urllib.request

def call(method, url, body=None, tenant="T"):
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(url, data, {"X-Tenant-Id": tenant, "X-Trace-Id": "test"}, method=method)
    try:
        with urllib.request.urlopen(request, timeout=10) as answer:
            return answer.status, answer.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()

def wait(what, check, seconds=40):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        try:
            result = check()
            if result:
                return result
        except OSError:
            pass
        time.sleep(0.5)
    sys.exit(f"{what}: not within {seconds} seconds")

STORAGE = "http://storage/api/"
wait("storage", lambda: call("GET", STORAGE + "?list-type=2&prefix=T/")[0] == 200)
for path in "T/A/Type/Confidence/window_1_1/agent/data.data", "T/A/tuning/decisions.data":
    assert call("PUT", STORAGE + path, {"path": path})[0] == 200, path
    status, body = call("GET", STORAGE + path)
    assert (status, json.loads(body)) == (200, {"path": path}), path
status, body = call("GET", STORAGE + "?list-type=2&prefix=T/A/")
assert status == 200 and b"<KeyCount>2</KeyCount>" in body and b"<Key>T/A/tuning/decisions.data</Key>" in body, body
assert call("GET", STORAGE + "T/A/none")[0] == 404
assert call("GET", STORAGE + "T/A/tuning/decisions.data", tenant="")[0] == 400
wait("expiry", lambda: call("GET", STORAGE + "T/A/Type/Confidence/window_1_1/agent/data.data")[0] == 404, 10)
assert call("GET", STORAGE + "T/A/tuning/decisions.data")[0] == 200, "a decision has expired"

# a full disk: what was stored before stays, and nothing is left of the new file
SMALL, STATE, WINDOW = "http://small/api/", "T/A/Type/remote/state.data", "T/A/Type/window_1_1/agent/data.data"
wait("small storage", lambda: call("GET", SMALL + "?list-type=2&prefix=T/")[0] == 200)
state = {"state": "x" * 50_000}
assert call("PUT", SMALL + STATE, state)[0] == 200
for path in STATE, WINDOW:
    assert call("PUT", SMALL + path, {"new": "y" * 500_000})[0] == 500, path
status, body = call("GET", SMALL + STATE)
assert status == 200 and json.loads(body) == state, f"the state is damaged: {status}, {len(body)} bytes"
status, body = call("GET", SMALL + "?list-type=2&prefix=")
assert b"<KeyCount>1</KeyCount>" in body, body
assert call("PUT", SMALL + WINDOW, state)[0] == 200, "the space is not free again"
print("as expected")
EOF

# debug writes whole learning files into the log
if docker logs "$name-storage" 2>&1 | grep -q '"eventLogLevel":"debug"'; then echo "the log has debug messages by default"; exit 1; fi
docker logs "$name-storage" 2>&1 | grep -q '"eventLogLevel":"info"' || { echo "the log has no messages at all"; exit 1; }
