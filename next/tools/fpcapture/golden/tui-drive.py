#!/usr/bin/env python3
"""Drives the official Codex CLI's interactive TUI in a pseudo-terminal for a
golden-sample capture (capture.sh with MODE=tui; README.md here).

    tui-drive.py PROMPT_FILE MOCK_URL TIMEOUT -- CODEX_BIN [ARGS...]

Starts the TUI with TERM=xterm-256color in a 48x160 pty, answers the
terminal queries crossterm sends (cursor position, device attributes,
colours), waits for the composer, pastes the prompt (bracketed paste, as a
user pasting it would) and presses Enter. It then watches mock-upstream's
/__requests until the turn has settled (no new request for a few seconds),
quits with Ctrl-C twice and prints the screen text (ANSI stripped) to
stdout. Exit status: the client's, or 124 on timeout.
"""
import json
import os
import pty
import re
import select
import signal
import struct
import sys
import termios
import fcntl
import time
import urllib.request

ROWS, COLS = 48, 160


def main():
    sep = sys.argv.index("--")
    prompt_file, mock_url, timeout = sys.argv[1], sys.argv[2], float(sys.argv[3])
    argv = sys.argv[sep + 1:]
    with open(prompt_file, "rb") as f:
        prompt = f.read()

    pid, fd = pty.fork()
    if pid == 0:
        os.environ["TERM"] = "xterm-256color"
        os.execv(argv[0], argv)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", ROWS, COLS, 0, 0))
    os.kill(pid, signal.SIGWINCH)

    deadline = time.monotonic() + timeout
    screen = bytearray()
    pending = bytearray()
    last_out = time.monotonic()
    state = "start"
    submitted_at = 0.0
    last_count, count_changed = -1, time.monotonic()
    quit_at = 0.0
    status = None

    def write(b):
        while b:
            n = os.write(fd, b)
            b = b[n:]

    def requests():
        try:
            with urllib.request.urlopen(mock_url + "/__requests", timeout=2) as r:
                data = json.load(r).get("data") or []
        except Exception:
            return -1, False
        resp = [e for e in data if e.get("path", "").endswith("/backend-api/codex/responses")]
        return len(data), bool(resp)

    while True:
        now = time.monotonic()
        if now > deadline:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            status = 124
            break
        r, _, _ = select.select([fd], [], [], 0.2)
        if r:
            try:
                chunk = os.read(fd, 65536)
            except OSError:
                chunk = b""
            if not chunk:
                _, st = os.waitpid(pid, 0)
                status = os.waitstatus_to_exitcode(st)
                break
            screen += chunk
            pending += chunk
            last_out = now
            # Terminal queries crossterm/ratatui make at start-up.
            while True:
                m = re.search(rb"\x1b\[6n|\x1b\[c|\x1b\[0c|\x1b\]1[01];\?(\x07|\x1b\\)|\x1b\[\?u", pending)
                if not m:
                    break
                q = m.group(0)
                if q == b"\x1b[6n":
                    write(b"\x1b[1;1R")
                elif q in (b"\x1b[c", b"\x1b[0c"):
                    write(b"\x1b[?62;22c")
                elif q.startswith(b"\x1b]10"):
                    write(b"\x1b]10;rgb:cccc/cccc/cccc\x1b\\")
                elif q.startswith(b"\x1b]11"):
                    write(b"\x1b]11;rgb:0000/0000/0000\x1b\\")
                del pending[: m.end()]
            if len(pending) > 64:
                del pending[:-64]
        if state == "start" and now - last_out > 2.5 and len(screen) > 0:
            write(b"\x1b[200~" + prompt + b"\x1b[201~")
            state = "pasted"
            submitted_at = now
        elif state == "pasted" and now - submitted_at > 1.5:
            write(b"\r")
            state = "running"
            submitted_at = now
        elif state == "running":
            n, seen = requests()
            if n != last_count:
                last_count, count_changed = n, now
            if seen and now - count_changed > 5:
                write(b"\x03")
                state = "quitting"
                quit_at = now
        elif state == "quitting" and now - quit_at > 1:
            write(b"\x03")
            state = "quit2"
            quit_at = now
        elif state == "quit2" and now - quit_at > 8:
            os.kill(pid, signal.SIGTERM)
            state = "killed"

    text = re.sub(rb"\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][0-9A-Za-z]|\x1b[=>78]", b"", bytes(screen))
    text = text.decode("utf-8", "replace")
    text = re.sub("[\u2800-\u28ff]+", " ", text)  # the start-up animation
    sys.stdout.write(re.sub(" {3,}", "  ", text))
    sys.stdout.write("\n")
    sys.exit(status if status is not None else 1)


if __name__ == "__main__":
    main()
