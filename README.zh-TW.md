# ScriptVault MCP (`sv`) — 使用指南

**語言：** [English](README.md) · [Bahasa Indonesia](README.id.md) · **繁體中文**

> 英文版（[README.md](README.md)）為主要版本；若內容有出入，以英文版為準。

ScriptVault MCP（`sv`）是單一執行檔的 MCP 伺服器（stdio），用來儲存已測試過的腳本與 CLI 指令，讓 AI 助理（Cursor、Claude Code、Claude Desktop）可以**依名稱與具型別的參數搜尋並執行**，不必在每次對話中從頭重寫腳本。

主要優點：
- **節省 token**：以簡短的工具呼叫重複使用已測試的腳本，並自動限制冗長的指令日誌。
- **更安全的執行**：內容雜湊核准、風險分級（`low`/`medium`/`high`）、路徑限制（`allowed_roots`），以及自動遮蔽機密。
- **可攜且為純文字**：每個腳本都以易讀的 Markdown 檔儲存（`~/.scriptvault/scripts/*.md`），並保留版本歷史。

---

## 1. 安裝

### 選項 A — 使用預先編譯的執行檔
從 [Releases 頁面](https://github.com/PutraAdiJaya/gigagrid-script-vault-mcp/releases)下載 `sv`（macOS/Linux）或 `sv.exe`（Windows）執行檔，放進 `PATH` 中的資料夾（或記下完整路徑，供 MCP 用戶端設定使用）。

### 選項 B — 從原始碼建置
需要 **Go 1.26+**（即 `go.mod` 中的版本）。不需要 C 編譯器（`CGO_ENABLED=0`）。

**Windows（PowerShell）：**
```powershell
$env:CGO_ENABLED='0'
go build -ldflags="-s -w" -o sv.exe ./cmd/sv
```

**macOS / Linux：**
```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o sv ./cmd/sv
```

驗證安裝：
```bash
sv --version
sv doctor
```

---

## 2. 連接你的 AI 用戶端

請在每個用戶端的設定中使用執行檔的**絕對路徑**；用戶端通常不會沿用你的 shell `PATH`。

### Cursor
加入 `.cursor/mcp.json`（每個專案）或 Cursor 的全域 MCP 設定：

```json
{
  "mcpServers": {
    "scriptvault": {
      "command": "D:\\path\\to\\sv.exe",
      "args": ["serve"]
    }
  }
}
```

### Claude Desktop
把相同的 `mcpServers` 區塊加入 `claude_desktop_config.json`：

| 安裝方式 | 設定檔 |
| --- | --- |
| Windows（安裝程式） | `%APPDATA%\Claude\claude_desktop_config.json` |
| Windows（Microsoft Store） | `%LOCALAPPDATA%\Packages\Claude_*\LocalCache\Roaming\Claude\claude_desktop_config.json` |
| macOS | `~/Library/Application Support/Claude/claude_desktop_config.json` |

之後請完全結束並重新開啟應用程式。Claude Desktop 沒有 `CLAUDE.md` 或 hook，因此依賴伺服器的 `instructions` 與工具說明，其中已要求模型先搜尋並使用參數。

### Claude Code
```bash
claude mcp add --scope user scriptvault -- /path/to/sv serve
```
`--scope user` 會讓伺服器在所有專案中可用；省略它則只註冊於目前專案。

### 同時使用多個用戶端
所有執行 `sv serve` 的用戶端共用同一個 `SV_HOME`（預設 `~/.scriptvault`）：腳本、版本、搜尋索引與核准紀錄。從 Claude Code 儲存的腳本，可以在 Claude Desktop 或 Cursor 中找到，核准一次即在所有用戶端生效。每個用戶端會啟動自己的 `sv serve` 程序；同時寫入由檔案鎖與 SQLite WAL 保護。

各用戶端不同之處：
- **`allowed_roots`**：預設為 `~/projects`、`~/work` 與伺服器啟動時所在的目錄。圖形介面用戶端會從其他目錄啟動伺服器，若看到 `path_not_allowed`，請在 `config.toml` 中列出你的專案資料夾。
- **核准**：不支援 MCP elicitation 的用戶端會收到 `confirmation_required`，並在終端機以 `sv pending` / `sv approve <id>` 核准。

### 初始化專案規則與 Hook（建議）
在任何專案目錄中執行：
```bash
sv init
```
這會設定：
- `.cursor/rules/scriptvault.mdc` — 指示 Cursor 在撰寫 shell 腳本前先搜尋／使用 ScriptVault。
- `CLAUDE.md` — 附加 ScriptVault 使用說明（以安全的標記區隔）。
- `.claude/settings.json` — 安裝 `PreToolUse` Bash hook（`sv hook-check`），並使用目前執行檔的絕對路徑。再次執行 `sv init` 會取代舊項目，而不是新增第二個。
- `.claude/settings.json` — 另外安裝 `Stop` hook（`sv summary --since-last --hook`），在每一輪結束時顯示一行摘要，例如 `ScriptVault: 5 runs (3 script, 2 exec) · 1 on warm PowerShell · ~80 tokens saved (est.)`。這行以 `systemMessage` 送出：只顯示給你看，不會加入模型的上下文，因此不耗用 token。沒有執行紀錄時不輸出任何內容。執行次數以 vault 為單位計算，而不是以對話為單位：多個對話共用同一個 `SV_HOME` 時，最先結束的那一輪會回報所有對話的執行。token 數字是估算值（程式碼大小以約 4 位元組為 1 個 token 計，每次執行扣除 60 個 token 的呼叫成本）。
- `.gitignore` — 若位於 git 儲存庫內，加入 `.scriptvault/`。

既有檔案會自動備份為 `.bak`。

> **此 hook 會封鎖該專案中的每一次 Bash 工具呼叫。** `sv hook-check` 一律以代碼 2 結束，並引導模型改用 `sv_exec`、`sv_run` 與 `sv_search`。若要再次允許一般 Bash，請從 `.claude/settings.json` 刪除 `hooks` 區塊。

---

## 3. 如何使用 ScriptVault

### 典型的 AI 工作流程
1. **先搜尋（`sv_search`）**：AI 尋找符合任務的現有腳本。
2. **依名稱執行（`sv_run`）**：以驗證過的具型別參數執行腳本，回傳精簡輸出（若腳本印出 `##SV_SUMMARY##` 區塊，則回傳該區塊）。
3. **一次性指令（`sv_exec`）**：安全地執行臨時指令，並限制輸出、檢查風險與遮蔽機密。同一指令成功執行 3 次後，ScriptVault 會建議儲存。
4. **儲存可重複使用的腳本（`sv_save`）**：儲存已驗證的腳本，附帶標籤、別名、具型別參數與版本追蹤。
5. **需要時讀取完整日誌（`sv_output`）**：若輸出被截斷（或以 `async: true` 執行），可用 `run_id` 分頁讀取 `stdout`、`stderr` 或合併日誌。

### 用參數，不要複製
與其保留多個只有路徑、數字或 URL 不同的副本，不如用一個帶 `params` 的腳本。把每個可能變動的值宣告為具型別的參數（含 `default`），並從環境變數 `SV_ARG_<name>` 讀取：

```bash
# 以 "copy-file" 儲存一次，params 為 src（string）、dest（string）、count（number，預設 1）
cp "$SV_ARG_src" "$SV_ARG_dest" && echo "copied $SV_ARG_count files"
```

之後模型只需以 `{"name":"copy-file","args":{"src":"a.txt","dest":"b/"}}` 呼叫 `sv_run`。由於引數不會改變腳本的內容雜湊，新的值不會要求重新核准。

`sv_save` 幫助保持腳本庫整潔：
- **近似重複檢查**：若程式碼除了字面值（URL、引號字串、路徑、數字）外與現有腳本相同，則不會儲存，回應會指出既有腳本（`near_duplicate: true`）。請以其他 `args` 執行，或以 `overwrite: true` 儲存來新增參數。設定 `allow_similar: true` 可仍然兩者都保留。非常短的片段不會被比較。
- **參數提示**：沒有 `params` 卻寫死 URL、路徑或數字的腳本會收到警告。
- **說明提示**：`description` 會隨每個 `sv_search` 結果回傳，因此超過 120 個字元的說明會收到警告。建議一句話：它做什麼、何時使用。參數說明只會透過 `sv_get` 讀取，因此搜尋時不耗費 token。

當一次性指令除了字面值之外與已儲存腳本相符時，`sv_exec` 也會回報 `similar`。

### MCP 工具參考

| 工具 | 用途 |
| --- | --- |
| `sv_search` | 以查詢字串與選用標籤搜尋已儲存的腳本 |
| `sv_run` | 依名稱執行已儲存的腳本，支援具型別 `args`、`dry_run`、`timeout_sec` 或 `async` |
| `sv_exec` | 透過安全執行器執行一次性 CLI 指令 |
| `sv_get` | 檢視腳本的 `meta`、`params`、`code` 或 `all`（可指定 `version`） |
| `sv_save` | 儲存新腳本，或以下一版覆寫（`overwrite: true`）；對未參數化的字面值與過長說明發出警告，並略過近似重複，除非設定 `allow_similar: true` |
| `sv_manage` | 生命週期操作：`delete`、`deprecate`、`activate`、`rollback`、`export` |
| `sv_output` | 依 `run_id` 分頁讀取執行的輸出與狀態 |

### 摘要標記小技巧
若腳本產生冗長日誌，請把最後的摘要包在 stdout 的 `##SV_SUMMARY##` 標記之間。`sv_run` 只會把摘要回傳給 AI，完整日誌則保留在磁碟上，供 `sv_output` 讀取：

```bash
echo "##SV_SUMMARY##"
echo "backup ok: 5 files archived"
echo "##SV_SUMMARY##"
```

---

## 4. CLI 參考

你可以直接在終端機管理與執行腳本（終端機指令由人發起，會略過 MCP 確認提示）：

| 指令 | 用途 |
| --- | --- |
| `sv serve` | 透過 stdio 啟動 MCP 伺服器 |
| `sv init [--dir <path>]` | 設定 Cursor 規則、`CLAUDE.md` 與 Claude Code hook |
| `sv list` | 列出所有已儲存的腳本 |
| `sv show <name> [--version n]` | 檢視腳本的中繼資料與程式碼 |
| `sv save <name> -d <desc> [-f file] [-r runtime] [--overwrite]` | 從檔案或 stdin 儲存腳本 |
| `sv run <name> [--arg k=v] [--dry-run] [--timeout s]` | 從終端機執行已儲存的腳本 |
| `sv trust <name>` | 信任腳本並核准其目前的內容雜湊 |
| `sv pending` | 列出待處理的 MCP 核准請求 |
| `sv approve <id>` / `sv deny <id>` | 核准或拒絕待處理的 MCP 請求 |
| `sv runs [-n limit]` | 檢視最近的執行歷史 |
| `sv diff <name> <v1> <v2>` | 比較腳本的兩個已儲存版本 |
| `sv secret set\|list\|delete [name]` | 管理儲存在作業系統金鑰圈中的機密 |
| `sv stats` | 顯示使用統計與預估的 token 節省量 |
| `sv summary [--since-last] [--hook]` | 一行執行摘要；`--since-last` 只回報先前摘要尚未回報的執行；`--hook` 以 Claude Code `systemMessage` 格式輸出 |
| `sv reindex` | 從 `scripts/*.md` 重建 `index.db` |
| `sv doctor` | 檢查執行環境、`SV_HOME`、設定與工具 token 預算 |

---

## 5. 核准與安全模型

- **內容雜湊核准**：`approvals.json` 記錄每個腳本已核准的 SHA-256 雜湊。每當腳本是新的、被覆寫、被回滾或被手動編輯時，透過 MCP 執行前都需要先確認。
- **高風險操作**：破壞性指令（例如 `rm -rf`、`DROP TABLE`、`git push --force`、`kubectl delete`）與 `delete` 操作，**每次執行都一律**需要確認。
- **當你的用戶端不支援 MCP elicitation 時**：
  - 在 `"cli"` 模式（預設）下，工具會回傳 `confirmation_required` 與 `pending_id`。請在終端機執行 `sv pending`，再執行 `sv approve <id>`（或 `sv deny <id>`），然後讓 AI 重試。
  - 在 `"deny"` 模式下，操作會立即被拒絕。
- **路徑與環境隔離**：
  - `cwd`、`path` 參數與 `export` 目的地必須位於 `allowed_roots` 之內。
  - 引數透過 `SV_ARG_<name>` 環境變數傳遞（絕不嵌入 shell 字串），並依型別／模式驗證。
  - 子程序只會收到最小的環境變數白名單，加上已宣告的機密。
- **機密**：
  - 以 `sv secret set MY_API_KEY` 儲存機密（存放於 Windows 認證管理員／macOS 鑰匙圈／Linux Secret Service，絕不寫入腳本檔）。
  - 在腳本的 `secrets` 清單中宣告所需的機密名稱。
  - 機密值與常見憑證格式（Bearer token、GitHub/AWS/OpenAI/Slack 金鑰、PEM 金鑰、`password=...`）會在工具輸出與執行日誌中自動遮蔽為 `***`。

> **重要說明：** ScriptVault 是縱深防禦，不是核心層級的沙箱。腳本以你的使用者帳號權限與網路存取權執行。核准前請務必檢視 `high` 風險的指令。

---

## 6. 設定與資料夾

ScriptVault 預設將資料儲存在 `~/.scriptvault`（可用 `SV_HOME` 環境變數覆寫）：

| 路徑 | 內容 |
| --- | --- |
| `scripts/<name>.md` | 使用中的腳本（唯一的事實來源） |
| `versions/<name>/<n>.md` | 已儲存的版本快照 |
| `index.db` | SQLite FTS5 搜尋索引與執行歷史（快取；隨時可用 `sv reindex` 重建） |
| `runs/<run_id>.log`（+ `.stdout`、`.stderr`） | 已遮蔽機密的執行日誌 |
| `approvals.json` | 已核准的腳本內容雜湊 |
| `pending/<id>.json` | CLI 核准佇列 |
| `secrets.json` | 僅含機密的**名稱**（值存放在作業系統金鑰圈） |
| `config.toml` | 選用的使用者設定 |

### `config.toml` 範例

只有在想自訂預設值時，才建立 `~/.scriptvault/config.toml`：

```toml
allowed_roots = ['~/projects', '~/work', 'D:/MyProjects']
default_timeout_sec = 60
max_timeout_sec = 3600
max_output_chars = 2000
max_args_bytes = 65536
max_code_bytes = 262144
confidence_threshold = 0.8
suggest_save_after_runs = 3
log_retention_days = 14
extra_high_risk_patterns = []
warm_powershell = false   # Windows：保持一個 PowerShell 行程常駐（實驗性，見下文）

[policy]
no_elicitation_fallback = "cli"   # "cli" | "deny"
confirm_new_or_changed = true

[runtimes]
powershell = ""   # 空白 = 自動偵測
bash = ""
sh = ""
cmd = ""
python = ""
node = ""
```

### Windows 上更快的 PowerShell（實驗性）

每次 `sv_run` / `sv_exec` 通常都會啟動一個新行程。在 Windows 上這正是慢的部分：新的 `pwsh` 需要 1–2 秒才能啟動，而 MCP 往返本身只有約 0.1 秒（`sv_search`）。設定 `warm_powershell = true`（或環境變數 `SV_WARM_POWERSHELL=1`）後，`sv serve` 會保持一個 PowerShell 行程常駐，並為每次 `powershell` 執行在其中建立全新的 runspace。

- 每次執行仍從乾淨狀態開始：變數、函式、目前目錄與 `$env:` 的變更不會帶到下一次執行。
- 結束代碼、輸出以及 `SV_ARG_*` / 機密的行為與冷啟動相同。輸出為純文字，不含冷啟動 `pwsh` 會加入的 ANSI 色碼。
- 逾時會終止 worker 及其啟動的所有行程，並在背景啟動新的 worker。worker 忙碌、啟動中或故障時到達的執行，會改用一般的冷啟動。
- 以 `Add-Type` 載入的組件會留在 worker 中，直到 `sv serve` 結束。
- 其他執行環境（`cmd`、`bash`、`python`、`node`）與其他平台不受影響。

**佐證**（`docs/evidence/latency-warm-powershell.json`，可用 `pwsh -File bench/latency/warm-vs-cold.ps1` 重現）：透過 MCP 的 `sv_exec` 往返時間中位數，每個案例 7 次，兩個伺服器在同一台 Windows 11 機器上並行：

| 指令 | 冷啟動 | 常駐 | 加速 |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 5,198 ms | 710 ms | 7.3× |
| `Get-ChildItem \| Select-Object -First 5` | 6,754 ms | 1,101 ms | 6.1× |
| `git status --short` | 8,420 ms | 4,153 ms | 2.0× |
| 輸出 + `Write-Error` | 7,527 ms | 3,672 ms | 2.0× |

量測期間機器 CPU 為 100%，因此絕對時間偏高；重點在於比例。會啟動其他程式的指令（例如 `git`）加速較少，因為那些程式仍需重新啟動。

**與終端機 shell 比較**（`docs/evidence/latency-terminal-vs-mcp.json`，可用 `pwsh -File bench/latency/terminal-vs-mcp.ps1` 重現）：相同指令在已開啟的 `pwsh`（如同終端機面板分頁）中執行，對比 `sv_exec`，sv 0.3.0，7 次的中位數：

| 指令 | 終端機 shell | `sv_exec` 冷啟動 | `sv_exec` 常駐 |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 0.4 ms | 41,744 ms | 5,665 ms |
| `Get-ChildItem \| Select-Object -First 5` | 18 ms | 18,475 ms | 2,561 ms |
| `git status --short` | 1,535 ms | 9,776 ms | 1,432 ms |
| 輸出 + `Write-Error` | 47 ms | 3,155 ms | 995 ms |

- 每一列中，常駐都比冷啟動快 3–7 倍。
- 對於會啟動其他程式的指令（`git`、`go`、`npm`），常駐與終端機相當：兩者都要等該程式啟動。
- 對於簡短的純 PowerShell 指令，終端機仍快得多；常駐每次執行仍有一些額外成本（新的 runspace、會被防毒軟體掃描的暫存指令檔、執行記錄）。
- 量測期間 CPU 約 99% 且負載不斷變化，請在同一列內比較。未計入代理端的成本：終端機面板需要一次呼叫執行、再一次呼叫讀取，且回傳完整輸出；`sv_exec` 只需一次呼叫，輸出經過截斷與遮蔽。

---

## 7. Token 節省概覽

使用 `tiktoken-go`（`cl100k_base`）對透過 stdio 執行的 MCP 伺服器實際量測。可用 `go run ./bench -sv ./sv -out docs/evidence/benchmark-cache.json` 重現（在 Windows 上，請把 Git Bash 的 `bash` 放在 `PATH` 最前面）。佐證檔案：
- `docs/evidence/benchmark-cache.json`：目前的建置（679 token 的工具定義），包含快取與無快取的情境。
- `docs/evidence/benchmark.json` 與下方圖表：0.1.0 的結果（630 token 的工具定義）。

![Token 節省基準測試圖表（0.1.0）](docs/evidence/token-savings-chart.png)

> 圖表（以及 `benchmark.json`）未計入以 `sv_save` 撰寫腳本的一次性成本，所以圖中顯示第 1 次執行即達損益平衡。下方表格已包含該成本，是較嚴格的看法。

**每次對話的固定成本**：679 token 的工具定義（預算 1,500），加上約 84 token 的伺服器指示，再加上執行過 `sv init` 的專案中 `CLAUDE.md` 區塊約 200 token。

**腳本重複使用，快取與無快取**（57 行腳本，工具定義每次對話只計一次）：

| 同一腳本的執行次數 | 不使用 ScriptVault | 使用 ScriptVault | 節省 |
| ---: | ---: | ---: | ---: |
| 1 | 870 | 1,651 | −90% |
| 2 | 1,740 | 1,846 | −6% |
| 3 | 2,610 | 2,041 | 22% |
| 5 | 4,350 | 2,431 | 44% |
| 10 | 8,700 | 3,406 | 61% |
| 20 | 17,400 | 5,356 | 69% |

第一次使用成本較高（腳本要寫一次，再加上工具定義）；之後每次重複使用約 **195 token**（`sv_search` + `sv_run`），而重寫並重新執行腳本需 870 token。損益平衡約在第三次執行。

**冗長輸出的限制**（`sv_exec`）：
- 50 KB 建置日誌：16,592 → 1,444 token（節省 91.3%）。
- 200 KB 建置日誌：66,334 → 1,448 token（節省 97.8%）。
- 完整日誌仍保留在磁碟上，可用 `sv_output` 分頁讀取。

**請謹慎看待這些數字**
- 數字來自只有單一腳本的合成情境，而非真實對話。請用 `sv stats` 檢查你自己的使用狀況（其中的「estimated tokens saved」是公式推估，不是量測值）。
- 若你的用戶端每次請求都對工具定義計費，而不是快取它們，節省量會縮小，在短對話中甚至可能變成負值（參見 `benchmark.json` 中的 `with_sv_overhead_*` 欄位）。
- 很短的腳本與只執行一次的指令，無法回收固定成本。
- 有些用戶端本身已會截斷過長的 shell 輸出，因此輸出限制帶來的好處可能比所示更小。
- 在 Windows 上，當防毒軟體掃描未簽署的執行檔時，程序啟動可能要花數秒；將 `sv.exe` 所在資料夾加入排除項目會有幫助。

---

## 8. 疑難排解

- **`path_not_allowed` 錯誤**：把你的工作目錄加入 `~/.scriptvault/config.toml` 的 `allowed_roots`。
- **Windows 上的 `bash`/`sh`**：當 `[runtimes]` 為空時，`sv` 會自動偵測 Git for Windows（`Program Files\Git`），且絕不使用 `System32\bash.exe`（WSL 啟動器）。若 Git 安裝在其他位置，請明確指定路徑（見下）。
- **Windows 上出現 `runtime_missing` 或選到錯誤的執行環境**：在 `config.toml` 的 `[runtimes]` 下明確指定執行檔路徑（例如 `bash = "C:/Program Files/Git/bin/bash.exe"` 或 `python = "C:/Python312/python.exe"`），然後執行 `sv doctor` 驗證。
- **手動編輯 `.md` 檔後搜尋結果不同步**：執行 `sv reindex` 重建 `index.db`。
- **Windows 上首次啟動很慢**：Windows Defender 可能在首次執行時掃描未簽署的 Go 執行檔；在 Windows 安全性中排除 `sv.exe` 所在資料夾可改善啟動時間。

---

## 9. 授權

MIT — 請見 [LICENSE](LICENSE)。Copyright (c) 2026 Putra Adi Jaya。
