#!/usr/bin/env python3
"""Offline, fail-closed conversion of retired plaza ownership into official override_file.
No network, database access or production writes. Prices are per-token in output.
"""
import argparse
import hashlib
import json
from decimal import Decimal
from pathlib import Path

FIELDS = {
    "input": "input_cost_per_token", "output": "output_cost_per_token",
    "cache_read": "cache_read_input_token_cost", "cache_write": "cache_creation_input_token_cost",
    "cache_write_1h": "cache_creation_input_token_cost_above_1hr",
    "cache_write_12h": "cache_creation_input_token_cost_above_12hr",
}

def number(value):
    if value is None or isinstance(value, bool):
        raise ValueError("a complete explicit quote is required")
    n = Decimal(str(value))
    if not n.is_finite() or n < 0:
        raise ValueError("prices and multipliers must be finite and nonnegative")
    return n

def convert(card):
    tiers = card.get("tiers", card.get("default_tiers", []))
    if len(tiers) not in (1, 2):
        raise ValueError("only flat or one-threshold ladders can be expressed losslessly; use channel intervals otherwise")
    if tiers[0].get("min_tokens") != 0 or tiers[-1].get("max_tokens") != 0:
        raise ValueError("incomplete context coverage")
    result = {dest: float(number(tiers[0].get(src)) / Decimal(1000000)) for src, dest in FIELDS.items()}
    result.update({k: float(number(card.get(k))) for k in ("fast_multiplier", "flex_multiplier", "ultrafast_multiplier")})
    result.update(long_context_input_token_threshold=0, long_context_input_cost_multiplier=1, long_context_output_cost_multiplier=1,
                  supports_service_tier=True, supports_prompt_caching=True, mode="chat")
    if len(tiers) == 2:
        lo, hi = tiers
        threshold = lo.get("max_tokens")
        if isinstance(threshold, bool) or not isinstance(threshold, int) or threshold <= 0 or hi.get("min_tokens") != threshold:
            raise ValueError("context tiers are not contiguous")
        ratios = {}
        for field in FIELDS:
            base, above = number(lo.get(field)), number(hi.get(field))
            if base == 0:
                if above != 0:
                    raise ValueError("zero-to-paid ladder requires channel interval prices")
            else:
                ratios[field] = above / base
        input_ratio = ratios.get("input", Decimal(1))
        if any(ratios.get(k, input_ratio) != input_ratio for k in FIELDS if k != "output"):
            raise ValueError("independent cache ladders require channel intervals")
        result.update(long_context_input_token_threshold=threshold,
                      long_context_input_cost_multiplier=float(input_ratio),
                      long_context_output_cost_multiplier=float(ratios.get("output", Decimal(1))))
    return result

def migrate(payload, existing=None):
    data = payload.get("data", payload) if isinstance(payload, dict) else payload
    records = data.get("plaza_records", []) if isinstance(data, dict) else data
    result = dict(existing or {})
    migrated = []
    for card in records:
        if card.get("billing_enabled") is not True or card.get("deleted"):
            continue
        model = card["id"].strip().lower()
        if not model or model in migrated:
            raise ValueError("empty or duplicate SKU")
        quote = convert(card)
        old = result.get(model, {})
        if not isinstance(old, dict) or any(k in old and old[k] != v for k, v in quote.items()):
            raise ValueError("override conflict for " + model + "; review explicitly before replacement")
        result[model] = {**old, **quote}
        migrated.append(model)
    return result, migrated

def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--input", type=Path, required=True)
    p.add_argument("--existing-override", type=Path)
    p.add_argument("--output", type=Path, required=True)
    a = p.parse_args()
    payload = json.loads(a.input.read_text())
    existing = json.loads(a.existing_override.read_text()) if a.existing_override else {}
    result, migrated = migrate(payload, existing)
    encoded = (json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True) + "\n").encode()
    # Exclusive publication; never overwrite another operator's configuration.
    with a.output.open("xb") as f:
        f.write(encoded)
    assert json.loads(a.output.read_bytes()) == result
    print(json.dumps({"output": str(a.output.resolve()), "sha256": hashlib.sha256(encoded).hexdigest(),
                      "source_sha256": hashlib.sha256(a.input.read_bytes()).hexdigest(), "models": migrated}, ensure_ascii=False))
if __name__ == "__main__":
    main()
