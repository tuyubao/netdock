#!/usr/bin/env python3
import argparse
import json
import socket
import struct
import sys
import time


def connect_socks(proxy_host: str, proxy_port: int, target_host: str, target_port: int, timeout: float):
    sock = socket.create_connection((proxy_host, proxy_port), timeout=timeout)
    sock.settimeout(timeout)
    sock.sendall(b"\x05\x01\x00")
    if sock.recv(2) != b"\x05\x00":
        raise RuntimeError("SOCKS authentication negotiation failed")
    host = target_host.encode()
    sock.sendall(b"\x05\x01\x00\x03" + bytes([len(host)]) + host + struct.pack("!H", target_port))
    response = sock.recv(4)
    if len(response) != 4 or response[1] != 0:
        raise RuntimeError(f"SOCKS connect failed: {response.hex()}")
    atyp = response[3]
    if atyp == 1:
        sock.recv(4)
    elif atyp == 3:
        sock.recv(sock.recv(1)[0])
    elif atyp == 4:
        sock.recv(16)
    sock.recv(2)
    return sock


def recv_exact(sock: socket.socket, size: int) -> bytes:
    chunks = []
    remaining = size
    while remaining:
        chunk = sock.recv(remaining)
        if not chunk:
            raise EOFError("unexpected EOF")
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--proxy-port", type=int, required=True)
    parser.add_argument("--target-host", default="poc-echo")
    parser.add_argument("--target-port", type=int, default=9000)
    parser.add_argument("--duration", type=float, default=10)
    parser.add_argument("--frames", type=int)
    parser.add_argument("--interval", type=float, default=0.02)
    parser.add_argument("--payload-size", type=int, default=1024)
    parser.add_argument("--timeout", type=float, default=2)
    parser.add_argument("--hold-after", type=float, default=0)
    parser.add_argument("--label", default="probe")
    args = parser.parse_args()
    started_wall = time.time_ns()
    started = time.monotonic_ns()
    sent = received = 0
    failure = None
    failure_mono_ns = None
    try:
        sock = connect_socks("127.0.0.1", args.proxy_port, args.target_host, args.target_port, args.timeout)
        deadline = time.monotonic() + args.duration
        seq = 0
        while (seq < args.frames) if args.frames is not None else (time.monotonic() < deadline):
            header = struct.pack("!QQ", seq, time.monotonic_ns())
            frame = header + bytes([seq & 0xFF]) * max(0, args.payload_size - len(header))
            sock.sendall(frame)
            sent += len(frame)
            echoed = recv_exact(sock, len(frame))
            received += len(echoed)
            if echoed != frame:
                raise RuntimeError(f"echo mismatch at sequence {seq}")
            seq += 1
            time.sleep(args.interval)
        if args.hold_after > 0:
            time.sleep(args.hold_after)
        sock.close()
    except Exception as exc:
        failure = f"{type(exc).__name__}: {exc}"
        failure_mono_ns = time.monotonic_ns()
    ended = time.monotonic_ns()
    result = {
        "label": args.label,
        "started_wall_ns": started_wall,
        "started_mono_ns": started,
        "ended_mono_ns": ended,
        "duration_ms": (ended - started) / 1_000_000,
        "failure_mono_ns": failure_mono_ns,
        "failure_after_ms": None if failure_mono_ns is None else (failure_mono_ns - started) / 1_000_000,
        "failure": failure,
        "frames": 0 if args.payload_size == 0 else sent // args.payload_size,
        "sent_bytes": sent,
        "received_bytes": received,
    }
    print(json.dumps(result, sort_keys=True))
    return 0 if failure is None else 1


raise SystemExit(main())
