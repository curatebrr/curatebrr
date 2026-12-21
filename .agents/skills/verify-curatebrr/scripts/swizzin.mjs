// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync, spawn } from "node:child_process"
import { once } from "node:events"
import { writeFileSync } from "node:fs"
import { join } from "node:path"

export const proxyAuth = { username: "dev", password: "fixture-browser-password" }

export async function startProxy({ scratch, app, publicOrigin, prefix }) {
  const port = new URL(publicOrigin).port
  const hash = execFileSync("openssl", ["passwd", "-apr1", "-stdin"], { input: proxyAuth.password })
  writeFileSync(join(scratch, "htpasswd"), `dev:${hash}`)
  execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
    "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1",
    "-keyout", "proxy.key", "-out", "proxy.crt"], { cwd: scratch, stdio: "ignore" })
  writeFileSync(join(scratch, "nginx.conf"), `
daemon off;
master_process off;
pid nginx.pid;
error_log stderr;
events {}
http {
  access_log off;
  client_body_temp_path body;
  proxy_temp_path proxy;
  fastcgi_temp_path fastcgi;
  scgi_temp_path scgi;
  uwsgi_temp_path uwsgi;
  upstream dev.curatebrr { server 127.0.0.1:${app.port}; }
  server {
    listen 127.0.0.1:${port} ssl;
    ssl_certificate proxy.crt;
    ssl_certificate_key proxy.key;
    location = ${prefix} { return 301 ${prefix}/$is_args$args; }
    location ${prefix}/ {
      auth_basic "Swizzin";
      auth_basic_user_file htpasswd;
      proxy_pass http://$remote_user.curatebrr;
      proxy_http_version 1.1;
      proxy_set_header Host $host;
      proxy_set_header X-Forwarded-Proto $scheme;
      proxy_set_header X-Forwarded-Host $http_host;
      proxy_set_header Authorization "";
      add_header X-Upstream $upstream_status always;
    }
  }
}`)
  const child = spawn(process.env.NGINX_BINARY || "nginx", ["-e", "stderr", "-p", scratch + "/", "-c", "nginx.conf"],
    { stdio: ["ignore", "ignore", "inherit"], detached: true })
  await once(child, "spawn")
  child.unref()
  return child
}
