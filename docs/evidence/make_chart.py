import json
import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.patches import FancyBboxPatch

d = json.load(open("docs/evidence/benchmark.json"))
A = d["scenario_a_script_reuse"]
B = d["scenario_b_output_capping"]
pts = {p["runs"]: p for p in A["points"]}

BG = "#0d1117"; PANEL = "#161b22"; GRID = "#30363d"; FG = "#e6edf3"; MUTED = "#8b949e"
RED = "#f85149"; GREEN = "#3fb950"; BLUE = "#58a6ff"; YELLOW = "#d29922"

plt.rcParams.update({"font.family": "DejaVu Sans", "text.color": FG, "axes.labelcolor": FG,
                     "xtick.color": FG, "ytick.color": FG, "axes.edgecolor": GRID})

fig = plt.figure(figsize=(16, 9), dpi=160, facecolor=BG)
fig.text(0.035, 0.945, "ScriptVault MCP — Token Savings Evidence", fontsize=24, weight="bold")
fig.text(0.035, 0.905, "Measured with tiktoken-go (cl100k_base) through a real MCP client session against the compiled sv binary  ·  reproduce: go run ./bench -sv ./sv",
         fontsize=11.5, color=MUTED)

# ---------- Chart 1 ----------
ax = fig.add_axes([0.055, 0.10, 0.52, 0.72], facecolor=PANEL)
runs = [1, 2, 3, 5, 10]
xs = list(range(len(runs)))
series = [
    ("Without ScriptVault (full script + full stdout)", "without_scriptvault", RED, "o", "-"),
    ("With ScriptVault, 630 overhead once per session", "with_sv_overhead_once_per_session", GREEN, "s", "-"),
    ("With ScriptVault, 630 overhead per reuse", "with_sv_overhead_1_request_per_reuse", BLUE, "^", "--"),
    ("With ScriptVault, 2×630 overhead per reuse", "with_sv_overhead_2_requests_per_reuse", YELLOW, "d", ":"),
]
for label, key, col, mk, ls in series:
    ys = [pts[r][key] for r in runs]
    ax.plot(xs, ys, marker=mk, color=col, linestyle=ls, linewidth=2.4, markersize=8, label=label)

def lab(idx, key, dx, dy, ha="center"):
    col = {s[1]: s[2] for s in series}[key]
    ax.annotate(f"{pts[runs[idx]][key]:,}", (idx, pts[runs[idx]][key]), textcoords="offset points",
                xytext=(dx, dy), ha=ha, fontsize=9.5, color=col, weight="bold")

W, O, R1, R2 = "without_scriptvault", "with_sv_overhead_once_per_session", "with_sv_overhead_1_request_per_reuse", "with_sv_overhead_2_requests_per_reuse"
# run 1
lab(0, R2, 9, 6, "left")
lab(0, W, -7, 12, "right")
lab(0, O, 0, -24)
# run 5 (index 3)
lab(3, R2, 0, 10)
lab(3, W, -8, 12, "right")
lab(3, R1, 10, -16, "left")
lab(3, O, 0, -20)
# run 10 (index 4)
lab(4, R2, 0, 10)
lab(4, W, -6, 11, "right")
lab(4, R1, -6, -18, "right")
lab(4, O, 0, 10)
ax.set_xticks(xs); ax.set_xticklabels([str(r) for r in runs]); ax.set_xlim(-0.35, len(runs) - 0.65)
ax.set_xlabel("Number of runs of the same 57-line maintenance script", fontsize=11.5)
ax.set_ylabel("Cumulative tokens", fontsize=11.5)
ax.set_title("Scenario A — Script reuse: cumulative tokens", fontsize=14, weight="bold", loc="left", pad=12)
ax.grid(True, color=GRID, linewidth=0.7, alpha=0.8)
ax.set_ylim(0, 16500)
ax.legend(loc="upper left", fontsize=9.8, facecolor=BG, edgecolor=GRID, labelcolor=FG, framealpha=0.95)
be = A["break_even_runs_overhead_once"]
ax.annotate(f"Break-even: run {be}\n(overhead once per session)", xy=(0.03, pts[1][O] + 120),
            xytext=(0.12, 6400), fontsize=10.5, color=GREEN, weight="bold",
            arrowprops=dict(arrowstyle="->", color=GREEN, lw=1.6))
for sp in ax.spines.values():
    sp.set_color(GRID)

# ---------- Chart 2 ----------
ax2 = fig.add_axes([0.65, 0.40, 0.32, 0.42], facecolor=PANEL)
labels = ["50 KB log", "200 KB log"]
without = [B["50kb"]["without_tokens"], B["200kb"]["without_tokens"]]
with_ = [B["50kb"]["with_tokens"], B["200kb"]["with_tokens"]]
import numpy as np
x = np.arange(2); w = 0.36
b1 = ax2.bar(x - w/2, without, w, color=RED, label="Raw stdout in context")
b2 = ax2.bar(x + w/2, with_, w, color=GREEN, label="ScriptVault (2,000-char cap + run_id)")
for bars in (b1, b2):
    for r in bars:
        ax2.annotate(f"{int(r.get_height()):,}", (r.get_x() + r.get_width()/2, r.get_height()), textcoords="offset points",
                     xytext=(0, 5), ha="center", fontsize=10, weight="bold")
for i, k in enumerate(["50kb", "200kb"]):
    ax2.annotate(f"−{B[k]['saved_pct']:.1f}%", (x[i] + w/2, with_[i]), textcoords="offset points", xytext=(0, 24),
                 ha="center", fontsize=12, color=GREEN, weight="bold")
ax2.set_xticks(x); ax2.set_xticklabels(labels, fontsize=11.5)
ax2.set_ylabel("Tokens", fontsize=11)
ax2.set_ylim(0, max(without) * 1.22)
ax2.set_title("Scenario B — Verbose output capping", fontsize=14, weight="bold", loc="left", pad=12)
ax2.grid(True, axis="y", color=GRID, linewidth=0.7, alpha=0.8)
ax2.legend(loc="upper left", fontsize=9.3, facecolor=BG, edgecolor=GRID, labelcolor=FG)
for sp in ax2.spines.values():
    sp.set_color(GRID)

# ---------- KPI badges ----------
kpis = [
    (f"{d['tool_definition_tokens']} / {d['tool_definition_budget']}", "tool definition tokens\n(7 tools, budget 1,500)"),
    ("3.07 ms", "10k-script FTS5 search p95\n(budget < 50 ms)"),
    ("< 1 s", "startup: 93 ms Linux,\n723 ms Windows"),
]
for i, (big, small) in enumerate(kpis):
    x0 = 0.65 + i * 0.108
    box = FancyBboxPatch((x0, 0.10), 0.098, 0.20, boxstyle="round,pad=0.006,rounding_size=0.012",
                         transform=fig.transFigure, facecolor=PANEL, edgecolor=GRID, linewidth=1.2)
    fig.patches.append(box)
    fig.text(x0 + 0.049, 0.215, big, ha="center", va="center", fontsize=19, weight="bold", color=BLUE)
    fig.text(x0 + 0.049, 0.145, small, ha="center", va="center", fontsize=8.6, color=MUTED, wrap=True)

fig.savefig("docs/evidence/token-savings-chart.png", facecolor=BG)
print("chart ok")
