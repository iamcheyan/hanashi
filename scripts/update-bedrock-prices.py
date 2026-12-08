#!/usr/bin/env python3
"""Regenerate from a downloaded https://models.dev/experimental/v2.0/api.json."""
from datetime import date
import json
import sys
from pathlib import Path


def cache_rates(cache):
    cache = cache or {}
    write = cache.get("write", (cache.get("explicit") or {}).get("write"))
    if isinstance(write, dict):
        write = next(iter(write.values()), None)
    return {"CacheRead": cache.get("read"), "CacheWrite": write}


models = json.loads(Path(sys.argv[1]).read_text())["amazon-bedrock"]["models"]
result = {}
for model_id, model in models.items():
    text = (model.get("cost") or {}).get("text", {})
    inp, out = text.get("input", {}), text.get("output", {})
    if model.get("type") != "chat" or any(v.get("unit", "token") != "token" for v in (inp, out)):
        continue
    if "price" not in inp or "price" not in out:
        continue
    base = {"Input": inp["price"], "Output": out["price"], **cache_rates(inp.get("cache"))}
    tiers = {}
    for field, price in (("Input", inp), ("Output", out)):
        for override in price.get("overrides", []):
            when = override.get("when", {})
            if list(when) != ["context"]:
                continue
            condition = when["context"]
            above = condition.get("gt", condition.get("gte"))
            if above is None:
                continue
            tier = tiers.setdefault(above, {**base, "Above": above})
            if "price" in override:
                tier[field] = override["price"]
            if field == "Input":
                tier.update({k: v for k, v in cache_rates(override.get("cache")).items() if v is not None})
    result[model_id] = {**base, "Tiers": list(tiers.values()), "Context": model.get("limit", {}).get("context", 0), "Source": f"models.dev v2 snapshot {date.today().isoformat()}"}
assert result
path = Path(__file__).resolve().parents[1] / "internal/chat/bedrock-prices.json"
path.write_text(json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True) + "\n")
print(f"Wrote {len(result)} Bedrock model prices")
