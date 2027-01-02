"""Generate private-lab configs, or exercise UT binaries on IPv4 loopback only.

Python 3.10+. Does not install services, set firewall rules or configure Mimic.
"""
import argparse
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import socket
import socketserver
import subprocess
import tempfile
import threading
import time
from contextlib import ExitStack, contextmanager


def direct(tag, address, port, host, target, network="udp"):
    return dict(type="direct", tag=tag, listen=address, listen_port=port,
                network=network, override_address=host, override_port=target)


def node(ins, out):
    return {"log": {"level": "info"}, "inbounds": ins, "outbounds": [out],
            "route": {"final": out["tag"]}}


def build(exit_node, hosts, modes, name, ports, cert, key, ca, test=None):
    # ports: public up, public down, origin up, origin down. Distinct even
    # on one host. A local entrance binds its public port directly.
    origin = hosts[exit_node]
    auth, secret = secrets.token_urlsafe(32), secrets.token_urlsafe(32)
    obfs = dict(type="meow", password=secret, fec=True)
    server_tls = dict(enabled=True, certificate_path=cert, key_path=key)
    client_tls = dict(enabled=True, server_name=name)
    if ca:
        client_tls["certificate_path"] = ca
    out = dict(type="hachimi", tag="pair", server=hosts["A"], server_port=ports[0],
               mambo=modes[0] == "M", password=auth, obfs=obfs, tls=client_tls,
               path_selection={"enabled": True}, handshake_ports=2, hachimi_trace=test is not None,
               download=dict(server=hosts["B"], server_port=ports[1], mambo=modes[1] == "M"))
    inputs = {n: [] for n in set("AB" + exit_node)}
    for i, edge in enumerate("AB"):
        role = ("up", "down")[i]
        port = ports[i]
        if edge != exit_node:
            port = ports[i + 2]
            inputs[edge].append(direct("relay-" + role, hosts[edge], ports[i], origin, port))
        inputs[exit_node].append(dict(type="hachimi", tag="origin-" + role,
                                      listen=origin, listen_port=port, obfs=obfs,
                                      users=[dict(name="lab", password=auth)],
                                      tls=server_tls, hachimi_trace=test is not None))
    configs = {n: node(inputs[n], {"type": "direct", "tag": "out"}) for n in sorted(inputs)}
    if test is None:
        ins = [dict(type="socks", tag="local", listen="127.0.0.1", listen_port=10808)]
    else:
        ins = [direct(proto, "127.0.0.1", listen, "127.0.0.1", dest, proto)
               for proto, listen, dest in test]
    configs["client"] = node(ins, out)
    return configs


def save(root, configs):
    root.mkdir(mode=0o700, exist_ok=False)
    for n, config in configs.items():
        with (root / (n + ".json")).open("x", encoding="utf-8") as f:
            json.dump(config, f, ensure_ascii=False, indent=2)
            f.write("\n")


def generate(a):
    if (a.exit == "C") != bool(a.c):
        raise SystemExit("supply --c only for --exit C")
    hosts = {n: str(ipaddress.IPv4Address(v)) for n, v in zip("ABC", (a.a, a.b, a.c)) if v}
    allowed = [ipaddress.ip_network(s) for s in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8")]
    if not all(any(ipaddress.ip_address(v) in net for net in allowed) for v in hosts.values()):
        raise SystemExit("use private lab or loopback IPv4 addresses")
    if not a.name.strip():
        raise SystemExit("empty certificate name")
    ports = list(range(a.base, a.base + 4))
    if not 1024 <= a.base <= 65532 or 10808 in ports:
        raise SystemExit("invalid port range or conflict with local SOCKS")
    configs = build(a.exit, hosts, a.modes, a.name, ports, a.cert, a.key, a.ca)
    save(a.output, configs)
    print("Generated one set. Keep private. Do not mix files from separate runs.")
    for n, cfg in configs.items():
        for entry in cfg["inbounds"]:
            print(n, entry["tag"], entry["listen"], entry["listen_port"])
    if "M" in a.modes:
        print("M needs an existing compatible Mimic at that entrance, not a TCP stream relay.")


class TCPHandler(socketserver.BaseRequestHandler):
    def handle(self):
        self.request.settimeout(15)
        while chunk := self.request.recv(65536):
            self.request.sendall(chunk)


class UDPHandler(socketserver.BaseRequestHandler):
    def handle(self):
        data, sock = self.request
        sock.sendto(data, self.client_address)


@contextmanager
def echo(server_class, handler):
    with server_class(("127.0.0.1", 0), handler) as server:
        th = threading.Thread(target=server.serve_forever, args=(0.05,), daemon=True)
        th.start()
        try:
            yield server.server_address[1]
        finally:
            server.shutdown()
            th.join(2)


def reserve():
    # The race after release is handled as a process/test failure, not a pass.
    with ExitStack() as s:
        ports = []
        for kind in [socket.SOCK_DGRAM] * 5 + [socket.SOCK_STREAM]:
            sock = s.enter_context(socket.socket(socket.AF_INET, kind))
            sock.bind(("127.0.0.1", 0))
            ports.append(sock.getsockname()[1])
        return ports


@contextmanager
def running(binary, root, names):
    with ExitStack() as stack:
        children = []
        try:
            for n in names:
                cfg = str(root / (n + ".json"))
                stream = stack.enter_context((root / (n + ".log")).open("xb"))
                subprocess.run([binary, "check", "-c", cfg], cwd=root, check=True,
                               stdout=stream, stderr=subprocess.STDOUT, timeout=15)
                proc = subprocess.Popen([binary, "run", "-c", cfg], cwd=root,
                                        stdout=stream, stderr=subprocess.STDOUT)
                children.append((n, proc))
            def alive():
                for n, proc in children:
                    if proc.poll() is not None:
                        raise RuntimeError(f"{n} exited: {proc.returncode}")
            time.sleep(0.6)
            alive()
            yield alive
        finally:
            for _, proc in reversed(children):
                if proc.poll() is None:
                    proc.terminate()
                try:
                    proc.wait(3)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


def exercise(tcp, udp, size):
    payload = secrets.token_bytes(size)
    begin = time.monotonic()
    with socket.create_connection(("127.0.0.1", tcp), timeout=15) as s:
        # Bounded chunks avoid deadlocking a full-duplex echo server.
        got = hashlib.sha256()
        for i in range(0, size, 32768):
            chunk = payload[i:i+32768]
            s.sendall(chunk)
            left = len(chunk)
            while left:
                part = s.recv(left)
                if not part:
                    raise RuntimeError("short TCP echo")
                got.update(part)
                left -= len(part)
        if got.digest() != hashlib.sha256(payload).digest():
            raise RuntimeError("TCP content differs")
    elapsed = time.monotonic() - begin
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as u:
        u.connect(("127.0.0.1", udp))
        u.settimeout(5)
        for n in (160, 1200, 4096):
            msg = secrets.token_bytes(n)
            u.send(msg)
            if u.recv(65535) != msg:
                raise RuntimeError(f"UDP echo differs: {n}")
    return round(elapsed, 4)


def smoke(a):
    binary = str(a.binary.resolve(strict=True))
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as s:
        root = Path(tmp).resolve()
        cert, key = str(root / "lab.crt"), str(root / "lab.key")
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                        "-days", "1", "-subj", "/CN=split.test", "-addext",
                        "subjectAltName=DNS:split.test", "-keyout", key, "-out", cert],
                       check=True, timeout=30, stderr=subprocess.DEVNULL, cwd=root)
        tcp = s.enter_context(echo(socketserver.ThreadingTCPServer, TCPHandler))
        udp = s.enter_context(echo(socketserver.UDPServer, UDPHandler))
        for origin in "ABC":
            ports = reserve()
            tasks = [("tcp", ports[5], tcp), ("udp", ports[4], udp)]
            configs = build(origin, dict.fromkeys("ABC", "127.0.0.1"), "HH", "split.test",
                            ports, cert, key, cert, tasks)
            folder = root / origin
            save(folder, configs)
            try:
                with running(binary, folder, [origin] + [n for n in configs if n != origin]) as alive:
                    elapsed = exercise(ports[5], ports[4], 1 << 20)
                    alive()
                print(json.dumps(dict(exit=origin, mode="HH", tcp_bytes=1 << 20,
                                      tcp_echo_seconds=elapsed, udp_sizes=[160, 1200, 4096], result="PASS")))
            except Exception:
                for log in sorted(folder.glob("*.log")):
                    # Loopback test only. Never print secrets or config dumps.
                    text = log.read_text(errors="replace")
                    print(origin, log.name, {k: text.count(k) for k in
                          ("event: open", "event: fail", "role=up", "role=down", "ERROR", "FATAL")})
                    if os.environ.get("GITHUB_ACTIONS"):  # can be read without a login
                        lines = [line[-300:] for line in text.splitlines() if re.search("ERROR|FATAL|panic", line)]
                        print(f"::error title=split on one host::{origin} {log.name}: " + "%0A".join(lines[-5:]).replace("\r", ""))
                raise


def main():
    if os.name == "posix":
        os.umask(0o077)
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(required=True)
    g = sub.add_parser("generate")
    g.add_argument("--exit", choices=list("ABC"), required=True)
    g.add_argument("--a", required=True)
    g.add_argument("--b", required=True)
    g.add_argument("--c")
    g.add_argument("--name", required=True, help="DNS name on the origin certificate")
    g.add_argument("--cert", required=True, help="certificate path on the origin")
    g.add_argument("--key", required=True, help="key path on the origin")
    g.add_argument("--ca", help="trust anchor path on the client")
    g.add_argument("--base", type=int, default=27031)
    g.add_argument("--modes", choices=("HH", "HM", "MH", "MM"), default="HH")
    g.add_argument("--output", type=Path, required=True)
    g.set_defaults(func=generate)
    t = sub.add_parser("smoke")
    t.add_argument("--binary", type=Path, required=True)
    t.set_defaults(func=smoke)
    a = p.parse_args()
    a.func(a)


if __name__ == "__main__":
    main()
