#!/usr/bin/env python3
"""Pick the fastest free models that can really code, for use from Cursor.

Every candidate is called with three checks: a bug fix through a tool call, a
short code-reading question, and a prompt as large as Cursor's. Only models that
pass all three are kept, fastest first. Writes cursor-catalog.json and
cursor.yaml into --out; run the proxy with that yaml and the model "jpcode".
"""
import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
PROVIDERS = {
    "groq": ("GROQ_API_KEY", "https://api.groq.com/openai/v1"),
    "cerebras": ("CEREBRAS_API_KEY", "https://api.cerebras.ai/v1"),
    "openrouter": ("OPENROUTER_API_KEY", "https://openrouter.ai/api/v1"),
    "nvidia-nim": ("NVIDIA_API_KEY", "https://integrate.api.nvidia.com/v1"),
    "huggingface": ("HF_API_KEY", "https://router.huggingface.co/v1"),
    "gemini": ("GEMINI_API_KEY", "https://generativelanguage.googleapis.com/v1beta/openai"),
    "mistral": ("MISTRAL_API_KEY", "https://api.mistral.ai/v1"),
}
STRONG = re.compile(r"gpt-oss-120b|qwen.*(coder|3\.[5-9])|kimi|deepseek|glm-[5-9]|"
                    r"devstral|codestral|minimax|nemotron-3-(super|ultra)", re.I)
SKIP = re.compile(r"embed|whisper|tts|guard|audio|image|vision|-vl\b|rerank", re.I)


def load_env(path):
    if not path.is_file():
        return
    for line in path.read_text().splitlines():
        m = re.match(r"\s*(?:export\s+)?([A-Za-z_]\w*)=(.*)$", line)
        if m and m[2].strip().strip("\"'"):
            os.environ.setdefault(m[1], m[2].strip().strip("\"'"))


def chat(provider, model, body, timeout=60):
    env, base = PROVIDERS[provider]
    req = urllib.request.Request(
        base + "/chat/completions",
        data=json.dumps({"model": model, **body}).encode(),
        headers={"Authorization": "Bearer " + os.environ[env],
                 "Content-Type": "application/json",
                 "User-Agent": "cursor-models/1.0"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)["choices"][0]["message"]


def ask(text, **extra):
    return {"messages": [{"role": "user", "content": text}],
            "temperature": 0, "max_tokens": 3000, **extra}


def check_tool(provider, model):
    tool = {"type": "function", "function": {
        "name": "replace_text", "description": "Replace text in the open file.",
        "parameters": {"type": "object", "required": ["old", "new"], "properties": {
            "old": {"type": "string"}, "new": {"type": "string"}}}}}
    msg = chat(provider, model, ask(
        "Fix the bug with the replace_text tool:\n\n"
        "def average(xs):\n    return sum(xs) / (len(xs) - 1)\n", tools=[tool]))
    args = json.loads(msg["tool_calls"][0]["function"]["arguments"])
    new = args["new"].replace(" ", "")
    return "len(xs)" in new and "-1" not in new


def check_reading(provider, model):
    msg = chat(provider, model, ask(
        "What does this Python print? Answer with the output only.\n\n"
        "x = [1, 2, 3]\ny = x\ny += [4]\nprint(len(x), sum(x[::2]))"))
    return "4 4" in (msg.get("content") or "")


def check_large(provider, model):
    filler = "".join(f"def helper_{i}(value):\n    return value * {i} + len('{i}')\n\n"
                     for i in range(1800))
    msg = chat(provider, model, ask(
        "SECRET_LIMIT = 7321\n\n" + filler +
        "\nWhat is the value of SECRET_LIMIT? Answer with the number only."), timeout=90)
    return "7321" in (msg.get("content") or "")


def measure(provider, model):
    times = []
    for check in (check_tool, check_reading, check_large):
        for attempt in (1, 2):
            start = time.monotonic()
            try:
                ok = check(provider, model)
            except urllib.error.HTTPError as e:
                if e.code == 429 and attempt == 1:
                    time.sleep(20)
                    continue
                return None, f"{check.__name__}: HTTP {e.code}"
            except Exception as e:  # timeout, no tool call, bad JSON
                return None, f"{check.__name__}: {type(e).__name__}"
            if not ok:
                return None, f"{check.__name__}: wrong answer"
            times.append(time.monotonic() - start)
            break
    return sum(times), "ok"


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--catalog", type=Path, default=REPO / "configs/catalog.json",
                    help="catalog from free-llm-scan (default: %(default)s)")
    ap.add_argument("--env", type=Path, default=REPO / ".env")
    ap.add_argument("--out", type=Path,
                    default=Path.home() / ".config/free-llm-proxy-router/cursor")
    ap.add_argument("--keep", type=int, default=6, help="models to keep")
    args = ap.parse_args()

    load_env(args.env)
    catalog = json.loads(args.catalog.read_text())
    by_provider = {}
    for e in catalog["entries"]:
        p, m = e["provider_id"], e["model_id"]
        if (p in PROVIDERS and os.environ.get(PROVIDERS[p][0]) and e.get("is_free")
                and STRONG.search(m) and not SKIP.search(m)):
            by_provider.setdefault(p, []).append(e)
    if not by_provider:
        sys.exit("no candidate: check the API keys in --env and run free-llm-scan update")

    def run(entries):  # one provider at a time, so the checks don't rate-limit each other
        out = []
        for e in entries:
            seconds, why = measure(e["provider_id"], e["model_id"])
            label = f"{seconds:6.1f}s" if seconds else "  --   "
            print(f"{label}  {e['provider_id']}/{e['model_id']}  {why}", flush=True)
            if seconds:
                out.append((seconds, e))
        return out

    with ThreadPoolExecutor(len(by_provider)) as pool:
        passed = sorted((r for rs in pool.map(run, by_provider.values()) for r in rs),
                        key=lambda r: r[0])
    if not passed:
        sys.exit("no model passed; previous files left untouched")

    args.out.mkdir(parents=True, exist_ok=True)
    chosen = [e for _, e in passed[:args.keep]]
    (args.out / "cursor-catalog.json").write_text(
        json.dumps({**catalog, "entries": chosen}, indent=2))

    cfg = (REPO / "configs/config.example.yaml").read_text()
    path = json.dumps(str((args.out / "cursor-catalog.json").resolve()))
    cfg, n = re.subn(r"(?m)^(catalog:\n(?:[ \t]*#.*\n)*  path: ).*$",
                     lambda m: m[1] + path, cfg)
    agent = ('  agents:\n    jpcode:\n      strategy: "adaptive"\n'
             '      defaults:\n        temperature: 0.2\n')
    if n != 1 or "  agents:\n" not in cfg:
        sys.exit("config.example.yaml changed shape; update this script")
    (args.out / "cursor.yaml").write_text(cfg.replace("  agents:\n", agent, 1))

    print(f"\nkept {len(chosen)} models, fastest first:")
    for seconds, e in passed[:args.keep]:
        print(f"  {e['provider_id']}/{e['model_id']}  ({seconds:.1f}s)")
    print(f"written to {args.out}")


if __name__ == "__main__":
    main()
