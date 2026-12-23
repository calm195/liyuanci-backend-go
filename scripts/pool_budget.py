"""离线核算单个数据库实例的最坏连接预算。只接收数字和职责名，不接收 DSN。"""

import argparse
import json
import re


def budget(limit, reserve, other, pools):
    """每一行对应同一职责的一类独立池，重叠数为额外存活的副本。"""
    if limit <= 0 or min(reserve, other) < 0 or not pools:
        raise ValueError("请核实总连接数、预留及池清单")
    allocations = {}
    for spec in pools:
        fields = spec.split(":")
        if len(fields) != 4 or not re.fullmatch(r"[a-z][a-z0-9_-]{0,30}", fields[0]):
            raise ValueError("每个池须指定职责、常驻实例、额外重叠实例和最大连接数")
        name = fields[0]
        if name in allocations or not all(re.fullmatch("[0-9]{1,6}", value) for value in fields[1:]):
            raise ValueError("职责重复或数量无效")
        instances, overlap, maximum = map(int, fields[1:])
        if instances + overlap == 0 or not 1 <= maximum <= 100:
            raise ValueError("池数量或连接上限无效")
        allocations[name] = (instances + overlap) * maximum
    required = sum(allocations.values()) + reserve + other
    return {"pools": allocations, "total": required, "remaining": limit - required,
            "within_budget": required <= limit}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--limit", type=int, required=True)
    parser.add_argument("--reserve", type=int, required=True)
    parser.add_argument("--other", type=int, required=True)
    parser.add_argument("--pool", action="append", required=True,
                        metavar="NAME:INSTANCES:OVERLAP:MAXOPEN")
    args = parser.parse_args()
    try:
        result = budget(args.limit, args.reserve, args.other, args.pool)
    except ValueError as exc:
        parser.error(str(exc))
    print(json.dumps(result, sort_keys=True))
    return 0 if result["within_budget"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
