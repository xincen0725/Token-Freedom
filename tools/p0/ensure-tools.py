#!/usr/bin/env python3
"""P1 build-gate preflight: probe the local Go toolchain. stdlib only.

Detect only — never install, write, or modify (verified under danger-full-access).
Exit code: 0 = every required tool present, 1 = at least one missing.

Detection:
  go        : "go" on PATH first (session saw only D:\\Projects\\tools\\go1.27.5),
              then D:\\Projects\\tools\\go1.27.5\\bin\\go.exe
  goimports : %USERPROFILE%\\go\\bin\\goimports.exe

Proxy note: no claim about a persisted proxy survives recheck — the machine
currently answers `GOPROXY=https://proxy.golang.org,direct`, so this script
reports that observed value without editing anything. 本机在装 goimports 时曾
实测 proxy.golang.org 超时、改用 goproxy.cn,direct，但那是安装期的会话报告项，
未写任何持久配置；如 P1 拉取依赖超时，用
`$env:GOPROXY='https://goproxy.cn,direct'` 对当前 shell 生效。
"""

import os
import pathlib
import subprocess
import sys

GO_DIR = pathlib.Path(r"D:\Projects\tools\go1.27.5\bin")
GOIMPORTS_DIR = pathlib.Path(os.environ.get("USERPROFILE", r"C:\Users\Administrator")) / "go" / "bin"

def _version(*cmd):
    try:
        return subprocess.run([*cmd, "version"], capture_output=True, text=True, timeout=30).stdout.strip()
    except OSError:
        return ""

def _go_version_of_binary(bin_path, go_path):
    try:
        out = subprocess.run([str(go_path), "version", str(bin_path)],
                             capture_output=True, text=True, timeout=30).stdout.strip()
        return out if out and "file format not recognized" not in out.lower() else ""
    except OSError:
        return ""

def _find(tool):
    from shutil import which
    found = which(tool)
    if found:
        return pathlib.Path(found)
    if tool == "go":
        candidate = GO_DIR / "go.exe"
    elif tool == "goimports":
        candidate = GOIMPORTS_DIR / "goimports.exe"
    else:
        return None
    return candidate if candidate.exists() else None

def main():
    required = ["go", "goimports"]
    missing = []
    go_path = _find("go")
    for tool in required:
        p = go_path if tool == "go" else _find(tool)
        if p is None:
            missing.append(tool)
            print("%-12s MISSING" % tool)
            continue
        if tool == "go":
            ver = _version(str(p))
        else:
            raw = _version(str(p))
            ver = raw or (_go_version_of_binary(p, go_path) if go_path else "")
        print("%-12s %s  %s" % (tool, p, ver or "(version call failed)"))
        if tool == "go":
            try:
                def _env_val(key):
                    out = subprocess.run([str(p), "env", key],
                                         capture_output=True, text=True, timeout=30).stdout.strip()
                    return out.splitlines()[0] if out else ""
                goproxy = _env_val("GOPROXY")
                gotoolchain = _env_val("GOTOOLCHAIN")
                print("  go env: GOPROXY=%s GOTOOLCHAIN=%s" % (goproxy, gotoolchain))
            except (OSError, ValueError, IndexError):
                print("  go env GOPROXY GOTOOLCHAIN: probe failed")
    try:
        import shutil
        gi = shutil.which("goimports")
    except OSError:
        gi = None
    if gi:
        print("goimports also on PATH: %s" % gi)
    else:
        print("goimports on PATH: no (expected — %s)" % (GOIMPORTS_DIR / "goimports.exe"))

    print("proxy note: 装 goimports 时曾实测 proxy.golang.org 超时、经 https://goproxy.cn,direct 安装")
    print("proxy note: 本机 go env GOPROXY 现为 https://proxy.golang.org,direct；任一均未持久化到项目")


    if missing:
        print("missing tool(s): %s — install them before P1 (go tip: ensure GOTOOLCHAIN=local so no toolchain download is attempted)"
              % ", ".join(missing))
        return 1
    print("all required tools present")
    return 0

if __name__ == "__main__":
    sys.exit(main())