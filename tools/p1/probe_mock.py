#!/usr/bin/env python3
"""P1 Mock 连通探测（P1.5 约定落地）：纯 stdlib，仅本地、不进 CI。

探测对象（只读，不复制旧代码）：
  1. 旧仓库 mock 开关连通性：GET http://127.0.0.1:8800/health 的 mock_upstream 字段；
  2. 12 故障注入场景（旧仓库 tests/fault_server.py 枚举，P1.5 表）可按需启动服务后
     POST /debug/fault/<scenario> 验证；本脚本只做开关连通探测与故障枚举清单自检。
"""
import json
import sys
import urllib.error
import urllib.request

OLD_GW_HEALTH = "http://127.0.0.1:8800/health"
FAULTSCENARIOS = [
    "timeout", "400", "401", "402", "403", "404", "422", "429", "500", "503",
    "malformed_sse", "broken_stream",
]


def probe_health(url: str) -> dict:
    with urllib.request.urlopen(url, timeout=5) as resp:
        return {"status": resp.status, "body": json.loads(resp.read().decode("utf-8"))}


def main() -> int:
    try:
        r = probe_health(OLD_GW_HEALTH)
    except (urllib.error.URLError, OSError) as exc:
        print(f"old gateway unreachable: {OLD_GW_HEALTH} ({exc})")
        return 1
    mock = r["body"].get("mock_upstream")
    print(f"old gateway reached: status={r['status']} mock_upstream={mock!r}")
    print(f"fault scenarios declared ({len(FAULTSCENARIOS)}): {FAULTSCENARIOS}")
    return 0


if __name__ == "__main__":
    sys.exit(main())