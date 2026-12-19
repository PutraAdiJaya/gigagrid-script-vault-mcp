import html, json, subprocess, pathlib
txt = pathlib.Path("docs/evidence/cli-output.txt").read_text()
lines = txt.rstrip("\n").split("\n")
def color(l):
    e = html.escape(l)
    if l.startswith("$ "):
        return f'<span class="prompt">$</span><span class="cmd">{html.escape(l[1:])}</span>'
    if l.startswith("--- PASS") or l == "PASS":
        return f'<span class="pass">{e}</span>'
    if l.startswith("--- FAIL") or l.startswith("FAIL"):
        return f'<span class="fail">{e}</span>'
    if l.startswith("==="):
        return f'<span class="run">{e}</span>'
    if l.startswith("ok "):
        return f'<span class="pass">{e}</span>'
    if "630" in l or "p95" in l or "startup" in l or "Est. tokens saved" in l:
        return f'<span class="hl">{e}</span>'
    return e
body = "\n".join(color(l) for l in lines)
doc = f"""<!doctype html><html><head><meta charset="utf-8"><style>
body {{ margin:0; background:#0b0f14; padding:36px; font-family:'DejaVu Sans', sans-serif; }}
.win {{ width:1180px; border-radius:12px; overflow:hidden; background:#0d1117; border:1px solid #30363d; box-shadow:0 18px 50px rgba(0,0,0,.55); }}
.bar {{ height:44px; background:#161b22; display:flex; align-items:center; padding:0 16px; border-bottom:1px solid #30363d; position:relative; }}
.dot {{ width:13px; height:13px; border-radius:50%; margin-right:8px; }}
.title {{ position:absolute; left:0; right:0; text-align:center; color:#8b949e; font-size:14px; }}
pre {{ margin:0; padding:22px 26px; color:#e6edf3; font-family:'DejaVu Sans Mono', monospace; font-size:15px; line-height:1.5; white-space:pre; }}
.prompt {{ color:#3fb950; font-weight:bold; }} .cmd {{ color:#79c0ff; font-weight:bold; }}
.pass {{ color:#3fb950; }} .fail {{ color:#f85149; }} .run {{ color:#8b949e; }} .hl {{ color:#f2cc60; }}
</style></head><body><div class="win"><div class="bar"><span class="dot" style="background:#ff5f57"></span><span class="dot" style="background:#febc2e"></span><span class="dot" style="background:#28c840"></span><span class="title">sv — ScriptVault MCP · real CLI output (Linux)</span></div><pre>{body}</pre></div></body></html>"""
pathlib.Path("/tmp/cli-evidence.html").write_text(doc)
n = len(lines)
height = 36*2 + 44 + 44 + int(n * 15 * 1.5) + 10
subprocess.run(["google-chrome", "--headless=new", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
                "--force-device-scale-factor=2", f"--window-size=1252,{height}",
                "--screenshot=/workspace/gigagrid-script-vault-mcp/docs/evidence/cli-evidence.png", "file:///tmp/cli-evidence.html"],
               check=True, capture_output=True)
print("lines", n, "height", height)
