#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
DBStudio 方言知识包清洗与校验工具。

职责：
1. 清除从 help_topic / 系统目录抓取时混入的截断签名、多签名拼接噪声与布尔运算符伪函数；
2. 优先保留高质量人工精修重载，剔除同形冗余机读重载；
3. 校验括号配对、参数结构合法性、snippet 占位语法与去重排序；
4. 输出规范化 JSON 至 internal/dialect/knowledge/*.json，供 Go `//go:embed` 直接内嵌。

用法：
  python3 scripts/knowledge/clean_knowledge.py --src <raw_dir> --out internal/dialect/knowledge
  python3 scripts/knowledge/clean_knowledge.py --verify internal/dialect/knowledge
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from typing import Any

# 不应作为 SQL 函数出现在函数表中的纯运算符 / 逻辑关键字
BLOCKED_NON_FUNCTIONS = {
    "AND", "OR", "XOR", "NOT", "DIV", "IS", "IN", "LIKE", "RLIKE", "REGEXP",
    "BETWEEN", "EXISTS", "CASE", "WHEN", "THEN", "ELSE", "END", "SOUNDS",
    "MEMBER", "COLLATE", "BINARY", "MATCH", "AGAINST",
}

# MySQL/PG 内部权限评估或调试噪音函数
NOISE_PREFIXES = (
    "CAN_ACCESS_",
    "INTERNAL_",
)


def is_balanced(text: str) -> bool:
    """检查圆括号与方括号是否成对闭合。"""
    stack: list[str] = []
    pairs = {")": "(", "]": "[", "}": "{"}
    in_quote = False
    for ch in text:
        if ch == "'":
            in_quote = not in_quote
            continue
        if in_quote:
            continue
        if ch in "([{":
            stack.append(ch)
        elif ch in ")]}":
            if not stack or stack[-1] != pairs[ch]:
                return False
            stack.pop()
    return not stack


def has_multi_sig_concat(sig: str) -> bool:
    """识别形如 `FOO(a,b), FOO(a,b,c)` 或 `COUNT(*) / COUNT(expr)` 的多签名拼接噪声。"""
    if "), " in sig or ")," in sig:
        return True
    if ") / " in sig:
        return True
    if sig.rstrip().endswith("|") or sig.rstrip().endswith("FOR"):
        return True
    return False


def clean_overload(fn_name: str, ov: dict[str, Any]) -> dict[str, Any] | None:
    sig = (ov.get("signature") or "").strip()
    if not sig:
        return None
    if not is_balanced(sig):
        return None

    # 特殊修复类似 `COUNT(*) / COUNT([DISTINCT] expr)` 的合法手工签名：拆为干净单签名
    if " / " in sig and sig.upper().startswith(fn_name.upper()):
        sig = sig.split(" / ", 1)[0].strip()
        if not is_balanced(sig):
            return None

    if has_multi_sig_concat(sig):
        return None

    # 清洗 params：剔除包含未闭合括号、逗号拼接脏参数的条目
    cleaned_params: list[dict[str, Any]] = []
    for p in ov.get("params") or []:
        pname = (p.get("name") or "").strip()
        if not pname or "(" in pname or ")" in pname:
            continue
        item: dict[str, Any] = {"name": pname}
        desc = (p.get("desc") or "").strip()
        if desc and not desc.startswith("参数 " + pname + ")"):
            item["desc"] = desc
        if p.get("optional"):
            item["optional"] = True
        cleaned_params.append(item)

    insert_text = (ov.get("insert_text") or "").strip()
    if not insert_text or not is_balanced(insert_text):
        if cleaned_params:
            placeholders = ", ".join(
                f"${{{idx}:{p['name']}}}" for idx, p in enumerate(cleaned_params, start=1)
            )
            insert_text = f"{fn_name}({placeholders})"
        else:
            insert_text = f"{fn_name}()"

    res: dict[str, Any] = {
        "signature": sig,
        "insert_text": insert_text,
    }
    if ov.get("returns"):
        res["returns"] = str(ov["returns"]).strip()
    if cleaned_params:
        res["params"] = cleaned_params
    else:
        res["params"] = []
    return res


def overload_quality(ov: dict[str, Any]) -> tuple[int, int, int]:
    """评估重载质量，用于优选保留最清晰的重载签名。"""
    params = ov.get("params") or []
    has_cn_desc = sum(
        1 for p in params if any("\u4e00" <= ch <= "\u9fff" for ch in (p.get("desc") or ""))
    )
    has_snippet = 1 if "${" in ov.get("insert_text", "") else 0
    has_returns = 1 if ov.get("returns") else 0
    return (has_cn_desc + has_returns * 2, has_snippet, len(params))


def dedupe_overloads(fn_name: str, overloads: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """去除重复/低质量同参重载，保留至多 3 个真正区分参数个数的清晰重载。"""
    cleaned: list[dict[str, Any]] = []
    for ov in overloads:
        c = clean_overload(fn_name, ov)
        if c is not None:
            cleaned.append(c)

    if not cleaned:
        return [{"signature": f"{fn_name}()", "insert_text": f"{fn_name}()", "params": []}]

    # 按参数个数分桶，每桶仅保留质量最高的一个签名（消除 ABS(expr) 与 ABS(X) 并存的噪音）
    by_arity: dict[int, dict[str, Any]] = {}
    for ov in cleaned:
        sig = ov["signature"]
        # 剔除有明确带参版本时混入的空壳 `FN()`（比如 ANY_VALUE(expr) + 机读噪声 ANY_VALUE()）
        arity = len(ov.get("params") or [])
        if arity == 0 and "(" in sig and not sig.endswith("()"):
            arity = -1  # 特殊语法形如 EXTRACT(unit FROM date) / CAST(expr AS type)
        prev = by_arity.get(arity)
        if prev is None or overload_quality(ov) > overload_quality(prev):
            by_arity[arity] = ov

    # 若存在带参重载，且 0 参版本只是裸 `FN()` 且不是已知可变无参函数（如 NOW/RAND/CURRENT_TIMESTAMP/VERSION/DATABASE），剔除噪声空壳
    allow_zero_arg = {
        "NOW", "CURDATE", "CURTIME", "CURRENT_DATE", "CURRENT_TIME", "CURRENT_TIMESTAMP",
        "LOCALTIME", "LOCALTIMESTAMP", "UTC_DATE", "UTC_TIME", "UTC_TIMESTAMP", "SYSDATE",
        "RAND", "RANDOM", "UUID", "VERSION", "DATABASE", "USER", "CURRENT_USER", "SESSION_USER",
        "ROW_NUMBER", "RANK", "DENSE_RANK", "PERCENT_RANK", "CUME_DIST", "COUNT",
        "GETDATE", "GETUTCDATE", "SYSDATETIME", "NEWID", "LAST_INSERT_ID", "FOUND_ROWS",
        "CHANGES", "TOTAL_CHANGES", "LAST_INSERT_ROWID", "PG_BACKEND_PID",
    }
    if len(by_arity) > 1 and 0 in by_arity and fn_name.upper() not in allow_zero_arg:
        zero_ov = by_arity[0]
        if zero_ov["signature"].upper() == f"{fn_name.upper()}()":
            del by_arity[0]

    ordered = list(by_arity.values())
    ordered.sort(key=lambda o: (-overload_quality(o)[0], len(o.get("params") or [])))
    return ordered[:3]


def clean_function(fn: dict[str, Any]) -> dict[str, Any] | None:
    name = (fn.get("name") or "").strip()
    if not name:
        return None
    upper = name.upper()
    if upper in BLOCKED_NON_FUNCTIONS:
        return None
    if any(upper.startswith(p) for p in NOISE_PREFIXES):
        return None
    if not re.match(r"^[A-Za-z_@][A-Za-z0-9_.$@]*$", name):
        return None

    overloads = dedupe_overloads(name, fn.get("overloads") or [])
    summary = (fn.get("summary") or "").strip()
    # 截断过长的英文机读摘要，保证提示卡片紧凑美观
    if len(summary) > 180:
        summary = summary[:177].rstrip() + "..."

    out: dict[str, Any] = {
        "name": name,
        "category": (fn.get("category") or "scalar").strip(),
        "summary": summary,
        "overloads": overloads,
    }
    for opt_key in ("since", "deprecated", "example", "pitfall"):
        val = (fn.get(opt_key) or "").strip()
        if val:
            out[opt_key] = val
    return out


def clean_pack(raw: dict[str, Any]) -> tuple[dict[str, Any], dict[str, int]]:
    stats = {"dropped_funcs": 0, "before_overloads": 0, "after_overloads": 0}
    out: dict[str, Any] = {}
    if raw.get("dialect"):
        out["dialect"] = raw["dialect"]
    if raw.get("extends"):
        out["extends"] = raw["extends"]
    if raw.get("remove"):
        out["remove"] = sorted({str(x).strip().upper() for x in raw["remove"] if str(x).strip()})

    out["keywords"] = sorted({str(x).strip().upper() for x in (raw.get("keywords") or []) if str(x).strip()})
    out["reserved_keywords"] = sorted({str(x).strip().upper() for x in (raw.get("reserved_keywords") or []) if str(x).strip()})
    out["data_types"] = sorted({str(x).strip().upper() for x in (raw.get("data_types") or []) if str(x).strip()})
    out["snippets"] = raw.get("snippets") or []

    dedup_funcs: dict[str, dict[str, Any]] = {}
    for fn in raw.get("functions") or []:
        stats["before_overloads"] += len(fn.get("overloads") or [])
        cleaned = clean_function(fn)
        if cleaned is None:
            stats["dropped_funcs"] += 1
            continue
        key = cleaned["name"].upper()
        if key not in dedup_funcs:
            dedup_funcs[key] = cleaned
    funcs = [dedup_funcs[k] for k in sorted(dedup_funcs.keys())]
    for fn in funcs:
        stats["after_overloads"] += len(fn.get("overloads") or [])
    out["functions"] = funcs
    return out, stats


def verify_dir(target_dir: Path) -> int:
    errors = 0
    files = sorted(target_dir.glob("*.json"))
    if not files:
        print(f"未找到任何知识包文件: {target_dir}", file=sys.stderr)
        return 1
    for p in files:
        data = json.loads(p.read_text(encoding="utf-8"))
        for fn in data.get("functions") or []:
            if fn["name"].upper() in BLOCKED_NON_FUNCTIONS:
                print(f"[ERR] {p.name}: 含禁用运算符 {fn['name']}", file=sys.stderr)
                errors += 1
            for ov in fn.get("overloads") or []:
                sig = ov.get("signature", "")
                if not is_balanced(sig):
                    print(f"[ERR] {p.name}: 括号不配对 {fn['name']} -> {sig}", file=sys.stderr)
                    errors += 1
                if has_multi_sig_concat(sig):
                    print(f"[ERR] {p.name}: 疑似多签名拼接 {fn['name']} -> {sig}", file=sys.stderr)
                    errors += 1
    if errors == 0:
        print(f"[OK] 校验通过，共 {len(files)} 份方言知识包，0 项脏签名/异常。")
    return 1 if errors else 0


def main() -> int:
    ap = argparse.ArgumentParser(description="DBStudio 方言知识包清洗与校验工具")
    ap.add_argument("--src", type=Path, help="原始知识包目录")
    ap.add_argument("--out", type=Path, help="清洗输出目录")
    ap.add_argument("--verify", type=Path, help="仅校验指定目录下的知识包")
    args = ap.parse_args()

    if args.verify:
        return verify_dir(args.verify)

    if not args.src or not args.out:
        ap.error("需要同时指定 --src 与 --out，或仅指定 --verify")

    args.out.mkdir(parents=True, exist_ok=True)
    total_before_ov = 0
    total_after_ov = 0
    total_dropped = 0
    total_fns = 0
    total_bytes = 0

    for p in sorted(args.src.glob("*.json")):
        raw = json.loads(p.read_text(encoding="utf-8"))
        cleaned, st = clean_pack(raw)
        dst = args.out / p.name
        payload = json.dumps(cleaned, ensure_ascii=False, separators=(",", ":"))
        dst.write_text(payload + "\n", encoding="utf-8")
        total_before_ov += st["before_overloads"]
        total_after_ov += st["after_overloads"]
        total_dropped += st["dropped_funcs"]
        total_fns += len(cleaned["functions"])
        total_bytes += len(payload.encode("utf-8"))
        print(
            f"{p.name:24s} kw={len(cleaned['keywords']):4d} "
            f"fn={len(cleaned['functions']):4d} "
            f"ov={st['before_overloads']:4d}->{st['after_overloads']:4d} "
            f"drop={st['dropped_funcs']:2d} size={len(payload)/1024:6.1f}KB"
        )

    print(
        f"\n汇总：函数 {total_fns} 个，重载 {total_before_ov} -> {total_after_ov}，"
        f"剔除噪音函数 {total_dropped} 个，总大小 {total_bytes/1024:.1f} KB"
    )
    return verify_dir(args.out)


if __name__ == "__main__":
    raise SystemExit(main())
