#!/usr/bin/env python3
"""Generate a Postman v2.1 collection from docs/swagger/swagger.json.

Usage: python3 scripts/swagger2postman.py [swagger.json] [output.json]
(or: make postman)

Extras over a plain conversion:
  * collection variables baseUrl, accessToken, refreshToken, userId, roleId
  * Bearer auth on the collection; public /auth/* requests use no auth
  * login and refresh requests save the returned tokens into the variables
  * example JSON bodies built from the schemas
"""
import json
import sys
import uuid

SPEC = sys.argv[1] if len(sys.argv) > 1 else "docs/swagger/swagger.json"
OUT = sys.argv[2] if len(sys.argv) > 2 else "docs/postman/checkin-api.postman_collection.json"

# Example values for request body fields, by property name.
EXAMPLES = {
    "email": "user@example.com",
    "name": "Jane Driver",
    "role": "driver",
    "timezone": "Asia/Bangkok",
    "status": "active",
    "code": "driver",
    "description": "Drivers doing daily vehicle checks",
    "device_id": "postman",
    "id_token": "<google-id-token>",
    "refresh_token": "{{refreshToken}}",
}
# Bodies that need a specific value rather than the generic example.
BODY_OVERRIDES = {
    ("/auth/dev-login", "post"): {"email": "{{devEmail}}", "device_id": "postman"},
    ("/admin/roles", "post"): {"code": "driver", "name": "Driver", "description": "Drivers doing daily vehicle checks"},
    ("/admin/roles/{id}", "patch"): {"name": "Driver", "description": "Drivers doing daily vehicle checks"},
}
# Path parameter -> collection variable.
PATH_VARS = {("/admin/users/{id}", "id"): "userId", ("/admin/roles/{id}", "id"): "roleId"}

SAVE_TOKENS = """const res = pm.response.json();
if (pm.response.code === 200 && res.data) {
    pm.collectionVariables.set("accessToken", res.data.access_token);
    pm.collectionVariables.set("refreshToken", res.data.refresh_token);
}"""
SAVE_ID = """const res = pm.response.json();
if (pm.response.code === 201 && res.data) pm.collectionVariables.set("{var}", res.data.id);"""
CLEAR_TOKENS = """if (pm.response.code === 204) {
    pm.collectionVariables.set("accessToken", "");
    pm.collectionVariables.set("refreshToken", "");
}"""


def resolve(spec, schema):
    ref = schema.get("$ref")
    return spec["definitions"][ref.split("/")[-1]] if ref else schema


def example_body(spec, schema):
    schema = resolve(spec, schema)
    return {name: EXAMPLES.get(name, "") for name in schema.get("properties", {})}


def build_item(spec, path, method, op):
    url_path = path
    path_vars = []
    query = []
    body = None
    form = []
    for p in op.get("parameters", []):
        if p["in"] == "path":
            var = PATH_VARS.get((path, p["name"]), p["name"])
            url_path = url_path.replace("{%s}" % p["name"], ":" + p["name"])
            path_vars.append({"key": p["name"], "value": "{{%s}}" % var, "description": p.get("description", "")})
        elif p["in"] == "query":
            q = {"key": p["name"], "value": str(p.get("default", "")), "description": p.get("description", "")}
            if "default" not in p:
                q["disabled"] = True
            query.append(q)
        elif p["in"] == "body":
            body = BODY_OVERRIDES.get((path, method)) or example_body(spec, p["schema"])
        elif p["in"] == "formData":
            f = {"key": p["name"], "description": p.get("description", "")}
            if p.get("type") == "file":
                f.update(type="file", src=[])  # pick the file in Postman
            else:
                f.update(type="text", value=str(EXAMPLES.get(p["name"], "")))
            if not p.get("required"):
                f["disabled"] = True
            form.append(f)

    segments = [s for s in url_path.split("/") if s]
    raw = "{{baseUrl}}/" + "/".join(segments)
    enabled = [q for q in query if not q.get("disabled")]
    if enabled:
        raw += "?" + "&".join(f"{q['key']}={q['value']}" for q in enabled)
    url = {"raw": raw, "host": ["{{baseUrl}}"], "path": segments}
    if query:
        url["query"] = query
    if path_vars:
        url["variable"] = path_vars

    request = {"method": method.upper(), "header": [], "url": url}
    if op.get("description"):
        request["description"] = op["description"]
    if form:
        request["body"] = {"mode": "formdata", "formdata": form}
    elif body is not None:
        request["header"].append({"key": "Content-Type", "value": "application/json"})
        request["body"] = {"mode": "raw", "raw": json.dumps(body, indent=2), "options": {"raw": {"language": "json"}}}
    if not op.get("security"):
        request["auth"] = {"type": "noauth"}

    script = None
    if path in ("/auth/google", "/auth/dev-login", "/auth/refresh"):
        script = SAVE_TOKENS
    elif path == "/auth/logout":
        script = CLEAR_TOKENS
    elif (path, method) == ("/admin/users", "post"):
        script = SAVE_ID.replace("{var}", "userId")
    elif (path, method) == ("/admin/roles", "post"):
        script = SAVE_ID.replace("{var}", "roleId")

    item = {"name": op.get("summary") or f"{method.upper()} {path}", "request": request}
    if script:
        item["event"] = [{"listen": "test", "script": {"type": "text/javascript", "exec": script.split("\n")}}]
    return item


def main():
    with open(SPEC) as f:
        spec = json.load(f)
    info = spec["info"]
    method_order = ["get", "post", "put", "patch", "delete"]
    folders = {}  # tag -> items, in first-seen order
    tag_order = ["auth", "me", "admin"]
    for path, ops in spec["paths"].items():
        for method in sorted(ops, key=method_order.index):
            op = ops[method]
            tag = (op.get("tags") or ["other"])[0]
            folders.setdefault(tag, []).append(build_item(spec, path, method, op))
    # Within auth, put the login requests first.
    auth_order = ["Dev login (no Google)", "Sign in with Google", "Refresh tokens", "Log out"]
    if "auth" in folders:
        folders["auth"].sort(key=lambda i: auth_order.index(i["name"]) if i["name"] in auth_order else 99)

    tags = sorted(folders, key=lambda t: tag_order.index(t) if t in tag_order else 99)
    collection = {
        "info": {
            # Stable id so re-imports update the same collection.
            "_postman_id": str(uuid.uuid5(uuid.NAMESPACE_URL, "checkin-api/postman")),
            "name": info["title"],
            "description": info.get("description", "")
            + "\n\nRun **auth / Dev login** (or Sign in with Google) first: it stores the tokens "
            "in collection variables, and every other request sends `Bearer {{accessToken}}`.\n\n"
            "Generated from docs/swagger/swagger.json by `make postman`; do not edit by hand.",
            "schema": "https://schema.getpostman.com/json/collection/v2.1.0/collection.json",
        },
        "auth": {"type": "bearer", "bearer": [{"key": "token", "value": "{{accessToken}}", "type": "string"}]},
        "variable": [
            {"key": "baseUrl", "value": "http://localhost:8080" + spec.get("basePath", "")},
            {"key": "devEmail", "value": "admin@example.com"},
            {"key": "accessToken", "value": ""},
            {"key": "refreshToken", "value": ""},
            {"key": "userId", "value": ""},
            {"key": "roleId", "value": ""},
        ],
        "item": [{"name": t, "item": folders[t]} for t in tags],
    }
    with open(OUT, "w") as f:
        json.dump(collection, f, indent=2, ensure_ascii=False)
        f.write("\n")
    count = sum(len(v) for v in folders.values())
    print(f"wrote {OUT}: {count} requests in {len(tags)} folders")


if __name__ == "__main__":
    main()
