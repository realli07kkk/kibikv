"""一次性测试 CA，专用于 127.0.0.1。不修改系统信任库。"""

import hashlib
import http.client
import json
import os
import secrets
import ssl

import vlib
from operations.lab import HOST


class Authority:
    def __init__(self, directory, name="ca"):
        self.root = directory / name
        self.root.mkdir(mode=0o700)
        self.ca = str(self.root / "ca.pem")
        config = self.root / "ca.cnf"
        config.write_text("""[req]
distinguished_name=dn
x509_extensions=ca
prompt=no
[dn]
CN=KibiKV temporary validation CA
[ca]
basicConstraints=critical,CA:TRUE
keyUsage=critical,keyCertSign,cRLSign
subjectKeyIdentifier=hash
""")
        self.openssl("req", "-new", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
                     "-keyout", "ca.key", "-out", self.ca, "-config", config)
        self.root.joinpath("leaf.cnf").write_text("""basicConstraints=CA:FALSE
subjectAltName=IP:127.0.0.1,DNS:localhost
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=clientAuth,serverAuth
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid:always
""")

    def openssl(self, *args):
        vlib.run(["openssl", *args], cwd=self.root, timeout=20)

    def issue(self, name):
        cert = self.root / (name + ".crt")
        key = self.root / (name + ".key")
        self.openssl("req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=" + name,
                     "-keyout", key, "-out", "request.csr")
        self.openssl("x509", "-req", "-in", "request.csr", "-CA", self.ca, "-CAkey", "ca.key",
                     "-set_serial", "0x" + secrets.token_hex(16), "-extfile", "leaf.cnf",
                     "-days", "2", "-sha256", "-out", cert)
        os.chmod(key, 0o600)
        return str(cert), str(key)

    def context(self, pair=None):
        ctx = ssl.create_default_context(cafile=self.ca)
        if pair:
            ctx.load_cert_chain(*pair)
        return ctx

    def files(self, pair, prefix="tls", *, outbound=False):
        return {prefix + "_cert_file": pair[0], prefix + "_key_file": pair[1],
                prefix + ("_ca_file" if outbound else "_client_ca_file"): self.ca}

    def environment(self, pair, prefix="KIBIKV_DASHBOARD_TLS"):
        return {k.upper(): v for k, v in self.files(pair, prefix, outbound=True).items()}


def fingerprint(pair):
    with open(pair[0]) as f:
        return hashlib.sha256(ssl.PEM_cert_to_DER_cert(f.read())).hexdigest()


def https(port, ctx, path, *, method="GET", body=None, status=200, headers=None):
    conn = http.client.HTTPSConnection(HOST, port, context=ctx, timeout=20)
    try:
        conn.request(method, path, body=json.dumps(body).encode() if body is not None else None,
                     headers={"Content-Type": "application/json", **(headers or {})})
        response = conn.getresponse()
        raw = response.read()
        try:
            result = json.loads(raw)
        except ValueError:
            result = raw.decode("utf-8", "replace")
        if response.status != status:
            label = path.split("?")[0].rsplit("/", 1)[0]
            detail = vlib.cause_text(result)[:160] if response.status == 800 else ""
            raise vlib.ValidationError(f"{method} {label}: expected HTTP {status}, got {response.status} {detail}")
        return result, response.headers
    finally:
        conn.close()
