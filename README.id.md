# ScriptVault MCP (`sv`) — Panduan Pengguna

**Bahasa:** [English](README.md) · **Bahasa Indonesia** · [繁體中文](README.zh-TW.md)

> Versi bahasa Inggris ([README.md](README.md)) adalah rujukan utama. Jika ada perbedaan, ikuti versi Inggris.

ScriptVault MCP (`sv`) adalah server MCP (stdio) satu binary yang menyimpan skrip dan perintah CLI yang sudah teruji, sehingga asisten AI (Cursor, Claude Code, Claude Desktop) dapat **mencari dan menjalankannya lewat nama + argumen bertipe**, tanpa menulis ulang skrip dari nol di setiap sesi.

Manfaat utama:
- **Hemat token**: pakai ulang skrip yang sudah teruji lewat pemanggilan tool yang singkat, dan batasi log perintah yang panjang secara otomatis.
- **Eksekusi lebih aman**: persetujuan berbasis hash isi, klasifikasi risiko (`low`/`medium`/`high`), pembatasan path (`allowed_roots`), dan penyamaran rahasia otomatis.
- **Portabel & teks biasa**: setiap skrip disimpan sebagai file Markdown yang mudah dibaca (`~/.scriptvault/scripts/*.md`) lengkap dengan riwayat versi.

---

## 1. Instalasi

### Opsi A — Pakai binary siap pakai
Unduh binary `sv` (macOS/Linux) atau `sv.exe` (Windows) dari [halaman Releases](https://github.com/PutraAdiJaya/gigagrid-script-vault-mcp/releases), lalu letakkan di folder yang ada di `PATH` (atau catat path lengkapnya untuk konfigurasi klien MCP).

### Opsi B — Build dari source
Membutuhkan **Go 1.26+** (versi di `go.mod`). Tidak perlu compiler C (`CGO_ENABLED=0`).

**Windows (PowerShell):**
```powershell
$env:CGO_ENABLED='0'
go build -ldflags="-s -w" -o sv.exe ./cmd/sv
```

**macOS / Linux:**
```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o sv ./cmd/sv
```

Verifikasi instalasi:
```bash
sv --version
sv doctor
```

---

## 2. Hubungkan ke Klien AI Anda

Gunakan **path absolut** ke binary di setiap konfigurasi klien; klien jarang memakai `PATH` shell Anda.

### Cursor
Tambahkan ke `.cursor/mcp.json` (per proyek) atau pengaturan MCP Cursor global:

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
Tambahkan blok `mcpServers` yang sama ke `claude_desktop_config.json`:

| Instalasi | File konfigurasi |
| --- | --- |
| Windows (installer) | `%APPDATA%\Claude\claude_desktop_config.json` |
| Windows (Microsoft Store) | `%LOCALAPPDATA%\Packages\Claude_*\LocalCache\Roaming\Claude\claude_desktop_config.json` |
| macOS | `~/Library/Application Support/Claude/claude_desktop_config.json` |

Setelah itu, tutup aplikasi sepenuhnya lalu buka lagi. Claude Desktop tidak memiliki `CLAUDE.md` maupun hook, jadi ia mengandalkan `instructions` server dan deskripsi tool, yang sudah menyuruh model mencari dulu dan memakai parameter.

### Claude Code
```bash
claude mcp add --scope user scriptvault -- /path/to/sv serve
```
`--scope user` membuat server tersedia di semua proyek. Hilangkan opsi itu untuk mendaftarkannya hanya di proyek saat ini.

### Memakai beberapa klien sekaligus
Semua klien yang menjalankan `sv serve` berbagi `SV_HOME` yang sama (default `~/.scriptvault`): skrip, versi, indeks pencarian, dan persetujuan. Skrip yang disimpan dari Claude Code bisa ditemukan dari Claude Desktop atau Cursor, dan persetujuan satu kali berlaku di semua klien. Tiap klien menjalankan proses `sv serve` sendiri; penulisan bersamaan dilindungi oleh file lock dan SQLite WAL.

Hal yang berbeda di tiap klien:
- **`allowed_roots`**: defaultnya `~/projects`, `~/work`, dan direktori tempat server dijalankan. Klien GUI menjalankan server dari direktori lain, jadi daftarkan folder proyek Anda di `config.toml` jika muncul `path_not_allowed`.
- **Persetujuan**: klien tanpa MCP elicitation menerima `confirmation_required` dan menyetujuinya di terminal dengan `sv pending` / `sv approve <id>`.

### Inisialisasi Aturan & Hook Proyek (Disarankan)
Di dalam direktori proyek mana pun, jalankan:
```bash
sv init
```
Perintah ini mengatur:
- `.cursor/rules/scriptvault.mdc` — menginstruksikan Cursor untuk mencari/memakai ScriptVault sebelum menulis skrip shell.
- `CLAUDE.md` — menambahkan petunjuk pemakaian ScriptVault (dengan penanda yang aman).
- `.claude/settings.json` — memasang hook Bash `PreToolUse` (`sv hook-check`) dengan path absolut binary yang sedang berjalan. Menjalankan `sv init` lagi akan menggantikan entri lama, bukan menambah entri kedua.
- `.claude/settings.json` — juga memasang hook `Stop` (`sv summary --since-last --hook`) yang menampilkan satu baris di akhir setiap giliran, misalnya `ScriptVault: 5 runs (3 script, 2 exec) · 1 on warm PowerShell · ~80 tokens saved (est.)`. Baris ini dikirim sebagai `systemMessage`: tampil untuk Anda, tetapi tidak masuk ke konteks model, jadi tidak memakan token. Kalau tidak ada run, hook tidak mencetak apa pun. Run dihitung per vault, bukan per chat: kalau beberapa chat memakai `SV_HOME` yang sama, giliran yang selesai lebih dulu melaporkan run dari semua chat itu. Angka token adalah estimasi (ukuran kode dengan ~4 byte per token, dikurangi 60 token biaya panggilan per run).
- `.gitignore` — menambahkan `.scriptvault/` jika berada di dalam repositori git.

File yang sudah ada dicadangkan otomatis ke `.bak`.

> **Hook ini memblokir setiap pemanggilan tool Bash di proyek tersebut.** `sv hook-check` selalu keluar dengan kode 2 dan mengarahkan model ke `sv_exec`, `sv_run`, dan `sv_search`. Agar Bash biasa diizinkan lagi, hapus blok `hooks` dari `.claude/settings.json`.

---

## 3. Cara Memakai ScriptVault

### Alur Kerja AI yang Umum
1. **Cari dulu (`sv_search`)**: AI mencari skrip yang sudah ada dan cocok dengan tugasnya.
2. **Jalankan lewat nama (`sv_run`)**: menjalankan skrip dengan argumen bertipe yang sudah divalidasi; mengembalikan output ringkas (atau blok `##SV_SUMMARY##` jika skrip Anda mencetaknya).
3. **Perintah sekali pakai (`sv_exec`)**: menjalankan perintah ad-hoc dengan aman, dengan pembatasan output, pemeriksaan risiko, dan penyamaran rahasia. Setelah 3 kali berhasil untuk perintah yang sama, ScriptVault menyarankan untuk menyimpannya.
4. **Simpan skrip yang bisa dipakai ulang (`sv_save`)**: menyimpan skrip yang sudah terbukti lengkap dengan tag, alias, parameter bertipe, dan pelacakan versi.
5. **Baca log lengkap bila perlu (`sv_output`)**: jika output terpotong (atau dijalankan dengan `async: true`), telusuri `stdout`, `stderr`, atau log gabungan per halaman memakai `run_id`.

### Parameterkan, jangan salin
Pilih satu skrip dengan `params` dibanding beberapa salinan yang hanya berbeda di path, angka, atau URL. Deklarasikan setiap nilai yang bisa berubah sebagai param bertipe (dengan `default`) dan bacalah dari environment sebagai `SV_ARG_<name>`:

```bash
# disimpan sekali sebagai "copy-file" dengan params src (string), dest (string), count (number, default 1)
cp "$SV_ARG_src" "$SV_ARG_dest" && echo "copied $SV_ARG_count files"
```

Selanjutnya model cukup memanggil `sv_run` dengan `{"name":"copy-file","args":{"src":"a.txt","dest":"b/"}}`. Karena argumen tidak pernah mengubah hash isi skrip, nilai baru tidak meminta persetujuan baru.

`sv_save` membantu menjaga pustaka tetap rapi:
- **Pemeriksaan near-duplicate**: jika kodenya identik dengan skrip yang sudah ada kecuali nilai literalnya (URL, string berkutip, path, angka), tidak ada yang disimpan dan respons menyebut skrip yang sudah ada (`near_duplicate: true`). Jalankan dengan `args` lain, atau simpan dengan `overwrite: true` untuk menambah params. Setel `allow_similar: true` untuk tetap menyimpan keduanya. Potongan yang sangat pendek tidak pernah dibandingkan.
- **Petunjuk param**: skrip tanpa `params` tetapi berisi URL, path, atau angka yang ditulis langsung akan mendapat peringatan.
- **Petunjuk deskripsi**: `description` dikembalikan di setiap hasil `sv_search`, jadi deskripsi lebih dari 120 karakter mendapat peringatan. Usahakan satu kalimat: apa yang dilakukan dan kapan dipakai. Deskripsi param hanya dibaca lewat `sv_get`, jadi tidak memakan token saat pencarian.

`sv_exec` juga melaporkan `similar` ketika perintah sekali pakai cocok dengan skrip tersimpan selain pada literalnya.

### Referensi Tool MCP

| Tool | Fungsi |
| --- | --- |
| `sv_search` | Cari skrip tersimpan lewat kueri dan tag opsional |
| `sv_run` | Jalankan skrip tersimpan lewat nama dengan `args` bertipe, `dry_run`, `timeout_sec`, atau `async` |
| `sv_exec` | Jalankan satu perintah CLI sekali pakai lewat runner yang aman |
| `sv_get` | Lihat `meta`, `params`, `code`, atau `all` dari sebuah skrip (opsional `version` tertentu) |
| `sv_save` | Simpan skrip baru atau timpa sebagai versi berikutnya (`overwrite: true`); memperingatkan literal yang belum diparameterkan dan deskripsi yang panjang, dan melewati near-duplicate kecuali `allow_similar: true` |
| `sv_manage` | Aksi siklus hidup: `delete`, `deprecate`, `activate`, `rollback`, `export` |
| `sv_output` | Baca output dan status sebuah run per halaman lewat `run_id` |

### Tips Penanda Ringkasan
Jika skrip menghasilkan log yang panjang, apit ringkasan akhir di antara penanda `##SV_SUMMARY##` pada stdout. `sv_run` hanya akan mengembalikan ringkasan itu ke AI, sementara log lengkap tetap tersimpan di disk untuk `sv_output`:

```bash
echo "##SV_SUMMARY##"
echo "backup ok: 5 files archived"
echo "##SV_SUMMARY##"
```

---

## 4. Referensi CLI

Anda bisa mengelola dan menjalankan skrip langsung dari terminal (perintah terminal dimulai oleh manusia dan melewati prompt konfirmasi MCP):

| Perintah | Fungsi |
| --- | --- |
| `sv serve` | Jalankan server MCP lewat stdio |
| `sv init [--dir <path>]` | Siapkan aturan Cursor, `CLAUDE.md`, dan hook Claude Code |
| `sv list` | Tampilkan semua skrip tersimpan |
| `sv show <name> [--version n]` | Lihat metadata dan kode skrip |
| `sv save <name> -d <desc> [-f file] [-r runtime] [--overwrite]` | Simpan skrip dari file atau stdin |
| `sv run <name> [--arg k=v] [--dry-run] [--timeout s]` | Jalankan skrip tersimpan dari terminal |
| `sv trust <name>` | Percayai skrip dan setujui hash isinya saat ini |
| `sv pending` | Tampilkan permintaan persetujuan MCP yang tertunda |
| `sv approve <id>` / `sv deny <id>` | Setujui atau tolak permintaan MCP yang tertunda |
| `sv runs [-n limit]` | Lihat riwayat eksekusi terbaru |
| `sv diff <name> <v1> <v2>` | Bandingkan dua versi tersimpan dari sebuah skrip |
| `sv secret set\|list\|delete [name]` | Kelola rahasia yang disimpan di keychain OS Anda |
| `sv stats` | Tampilkan statistik pemakaian dan perkiraan penghematan token |
| `sv summary [--since-last] [--hook]` | Ringkasan run satu baris; `--since-last` hanya melaporkan run yang belum dilaporkan ringkasan sebelumnya; `--hook` mencetaknya sebagai `systemMessage` Claude Code |
| `sv reindex` | Bangun ulang `index.db` dari `scripts/*.md` |
| `sv doctor` | Periksa runtime, `SV_HOME`, konfigurasi, dan anggaran token tool |

---

## 5. Persetujuan & Model Keamanan

- **Persetujuan berbasis hash isi**: `approvals.json` mencatat hash SHA-256 yang disetujui untuk tiap skrip. Setiap kali skrip baru, ditimpa, di-rollback, atau diedit manual, eksekusi lewat MCP memerlukan konfirmasi terlebih dahulu.
- **Aksi berisiko tinggi**: perintah destruktif (mis. `rm -rf`, `DROP TABLE`, `git push --force`, `kubectl delete`) dan aksi `delete` **selalu** memerlukan konfirmasi di setiap eksekusi.
- **Jika klien Anda tidak mendukung MCP elicitation**:
  - Pada mode `"cli"` (default), tool mengembalikan `confirmation_required` beserta `pending_id`. Jalankan `sv pending`, lalu `sv approve <id>` (atau `sv deny <id>`) di terminal, dan biarkan AI mencoba lagi.
  - Pada mode `"deny"`, aksi langsung ditolak.
- **Isolasi path & environment**:
  - `cwd`, parameter `path`, dan tujuan `export` harus berada di dalam `allowed_roots`.
  - Argumen dikirim lewat variabel environment `SV_ARG_<name>` (tidak pernah disisipkan ke string shell) dan divalidasi menurut tipe/pola.
  - Proses anak hanya menerima allowlist environment minimal ditambah rahasia yang dideklarasikan.
- **Rahasia**:
  - Simpan rahasia dengan `sv secret set MY_API_KEY` (tersimpan di Windows Credential Manager / macOS Keychain / Linux Secret Service — tidak pernah di file skrip).
  - Deklarasikan nama rahasia yang dibutuhkan di daftar `secrets` pada skrip.
  - Nilai rahasia dan pola kredensial umum (token Bearer, kunci GitHub/AWS/OpenAI/Slack, kunci PEM, `password=...`) otomatis disamarkan (`***`) di output tool dan log run.

> **Catatan penting:** ScriptVault adalah pertahanan berlapis, bukan sandbox tingkat kernel. Skrip berjalan dengan hak akses dan akses jaringan akun pengguna Anda. Selalu tinjau perintah berisiko `high` sebelum menyetujuinya.

---

## 6. Konfigurasi & Folder Data

Secara default, ScriptVault menyimpan data di `~/.scriptvault` (ubah dengan variabel environment `SV_HOME`):

| Path | Isi |
| --- | --- |
| `scripts/<name>.md` | Skrip aktif (sumber kebenaran) |
| `versions/<name>/<n>.md` | Snapshot versi tersimpan |
| `index.db` | Indeks pencarian SQLite FTS5 + riwayat run (cache; bangun ulang kapan saja dengan `sv reindex`) |
| `runs/<run_id>.log` (+ `.stdout`, `.stderr`) | Log run yang sudah disamarkan |
| `approvals.json` | Hash isi skrip yang disetujui |
| `pending/<id>.json` | Antrean persetujuan CLI |
| `secrets.json` | Hanya **nama** rahasia (nilainya ada di keychain OS) |
| `config.toml` | Konfigurasi pengguna opsional |

### Contoh `config.toml`

Buat `~/.scriptvault/config.toml` hanya jika Anda ingin mengubah nilai default:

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
warm_powershell = false   # Windows: satu proses PowerShell tetap hidup (eksperimental, lihat di bawah)

[policy]
no_elicitation_fallback = "cli"   # "cli" | "deny"
confirm_new_or_changed = true

[runtimes]
powershell = ""   # kosong = deteksi otomatis
bash = ""
sh = ""
cmd = ""
python = ""
node = ""
```

### PowerShell lebih cepat di Windows (eksperimental)

Biasanya setiap `sv_run` / `sv_exec` menyalakan proses baru. Di Windows itulah bagian yang lambat: `pwsh` baru butuh 1–2 detik untuk start, sedangkan round trip MCP-nya sendiri sekitar 0,1 detik (`sv_search`). Dengan `warm_powershell = true` (atau variabel lingkungan `SV_WARM_POWERSHELL=1`), `sv serve` menjaga satu proses PowerShell tetap hidup dan memberi setiap run `powershell` runspace baru di dalamnya.

- Setiap run tetap mulai bersih: variabel, fungsi, direktori kerja, dan perubahan `$env:` tidak terbawa ke run berikutnya.
- Exit code, output, serta `SV_ARG_*` / secret berperilaku sama seperti run cold. Output berupa teks polos, tanpa kode warna ANSI yang ditambahkan `pwsh` cold.
- Timeout mematikan worker beserta semua proses yang dijalankannya; worker baru disiapkan di latar belakang. Run yang datang saat worker sibuk, sedang start, atau rusak memakai cold spawn biasa.
- Assembly yang dimuat dengan `Add-Type` tetap termuat di worker sampai `sv serve` berhenti.
- Runtime lain (`cmd`, `bash`, `python`, `node`) dan platform lain tidak berubah.

**Bukti** (`docs/evidence/latency-warm-powershell.json`, ulangi dengan `pwsh -File bench/latency/warm-vs-cold.ps1`): median round trip `sv_exec` lewat MCP, 7 run per kasus, kedua server berjalan berdampingan di mesin Windows 11 yang sama:

| Perintah | Cold | Warm | Lebih cepat |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 5.198 ms | 710 ms | 7,3× |
| `Get-ChildItem \| Select-Object -First 5` | 6.754 ms | 1.101 ms | 6,1× |
| `git status --short` | 8.420 ms | 4.153 ms | 2,0× |
| output + `Write-Error` | 7.527 ms | 3.672 ms | 2,0× |

CPU mesin sedang 100% saat pengukuran ini, jadi waktu absolutnya tinggi; yang penting adalah perbandingannya. Perintah yang menjalankan program lain (seperti `git`) mendapat percepatan lebih kecil, karena program itu tetap start dari awal.

**Dibandingkan dengan shell terminal** (`docs/evidence/latency-terminal-vs-mcp.json`, ulangi dengan `pwsh -File bench/latency/terminal-vs-mcp.ps1`): perintah yang sama diketik di `pwsh` yang sudah terbuka (seperti tab terminal panel) dibandingkan dengan `sv_exec`, sv 0.3.0, median dari 7 run:

| Perintah | Shell terminal | `sv_exec` cold | `sv_exec` warm |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 0,4 ms | 41.744 ms | 5.665 ms |
| `Get-ChildItem \| Select-Object -First 5` | 18 ms | 18.475 ms | 2.561 ms |
| `git status --short` | 1.535 ms | 9.776 ms | 1.432 ms |
| output + `Write-Error` | 47 ms | 3.155 ms | 995 ms |

- Warm 3–7× lebih cepat dari cold di setiap baris.
- Untuk perintah yang menjalankan program lain (`git`, `go`, `npm`), warm setara dengan terminal: keduanya menunggu program itu start.
- Untuk perintah PowerShell murni yang singkat, terminal masih jauh lebih cepat; warm masih punya overhead per run (runspace baru, file script sementara yang dipindai antivirus, log run).
- CPU sekitar 99% dan bebannya berubah selama pengukuran, jadi bandingkan dalam satu baris. Biaya di sisi agen tidak dihitung: terminal panel butuh satu panggilan untuk menjalankan dan satu lagi untuk membaca, dan mengembalikan output utuh; `sv_exec` cukup satu panggilan dengan output yang dipotong dan disamarkan.

---

## 7. Ringkasan Penghematan Token

Diukur dengan `tiktoken-go` (`cl100k_base`) terhadap server MCP yang berjalan lewat stdio. Ulangi dengan `go run ./bench -sv ./sv -out docs/evidence/benchmark-cache.json` (di Windows, letakkan `bash` dari Git Bash paling depan di `PATH`). File bukti:
- `docs/evidence/benchmark-cache.json`: build saat ini (definisi tool 679 token), termasuk skenario cache vs non-cache.
- `docs/evidence/benchmark.json` dan grafik di bawah: hasil 0.1.0 (definisi tool 630 token).

![Grafik benchmark penghematan token (0.1.0)](docs/evidence/token-savings-chart.png)

> Grafik (dan `benchmark.json`) tidak menghitung biaya sekali bayar untuk menulis skrip dengan `sv_save`, itulah sebabnya grafik menunjukkan titik impas di run ke-1. Tabel di bawah menyertakan biaya itu dan merupakan pandangan yang lebih ketat.

**Biaya tetap per sesi**: 679 token definisi tool (anggaran 1.500) ditambah sekitar 84 token instruksi server, ditambah kira-kira 200 token untuk blok `CLAUDE.md` di proyek yang sudah menjalankan `sv init`.

**Pemakaian ulang skrip, dengan cache vs tanpa cache** (skrip 57 baris, definisi tool dihitung sekali per sesi):

| Jumlah run skrip yang sama | Tanpa ScriptVault | Dengan ScriptVault | Hemat |
| ---: | ---: | ---: | ---: |
| 1 | 870 | 1.651 | −90% |
| 2 | 1.740 | 1.846 | −6% |
| 3 | 2.610 | 2.041 | 22% |
| 5 | 4.350 | 2.431 | 44% |
| 10 | 8.700 | 3.406 | 61% |
| 20 | 17.400 | 5.356 | 69% |

Pemakaian pertama lebih mahal (skrip ditulis sekali, ditambah definisi tool); setiap pemakaian ulang sekitar **195 token** (`sv_search` + `sv_run`) dibanding 870 untuk menulis ulang dan menjalankan ulang skrip. Titik impas ada di sekitar run ketiga.

**Pembatasan output yang panjang** (`sv_exec`):
- Log build 50 KB: 16.592 → 1.444 token (hemat 91,3%).
- Log build 200 KB: 66.334 → 1.448 token (hemat 97,8%).
- Log lengkap tetap ada di disk dan bisa ditelusuri dengan `sv_output`.

**Baca angka ini dengan hati-hati**
- Angka berasal dari skenario sintetis dengan satu skrip, bukan dari sesi nyata. Cek pemakaian Anda sendiri dengan `sv stats` ("estimated tokens saved" di sana adalah rumus, bukan pengukuran).
- Jika klien Anda menagih definisi tool di setiap permintaan alih-alih menyimpannya di cache, penghematan mengecil dan bisa menjadi negatif untuk sesi pendek (lihat kolom `with_sv_overhead_*` di `benchmark.json`).
- Skrip pendek dan perintah yang hanya dijalankan sekali tidak akan menutup biaya tetap.
- Beberapa klien sudah memotong output shell yang panjang sendiri, sehingga keuntungan pembatasan output bisa lebih kecil dari yang ditampilkan.
- Start-up proses di Windows bisa memakan beberapa detik ketika antivirus memindai binary yang tidak bertanda tangan; mengecualikan folder `sv.exe` membantu.

---

## 8. Pemecahan Masalah

- **Error `path_not_allowed`**: tambahkan direktori kerja Anda ke `allowed_roots` di `~/.scriptvault/config.toml`.
- **`bash`/`sh` di Windows**: ketika `[runtimes]` kosong, `sv` mendeteksi Git for Windows (`Program Files\Git`) secara otomatis dan tidak pernah memakai `System32\bash.exe` (peluncur WSL). Jika Git terpasang di tempat lain, setel path-nya secara eksplisit (lihat di bawah).
- **`runtime_missing` atau runtime yang salah terpilih di Windows**: setel path executable secara eksplisit di bawah `[runtimes]` pada `config.toml` (misalnya `bash = "C:/Program Files/Git/bin/bash.exe"` atau `python = "C:/Python312/python.exe"`), lalu jalankan `sv doctor` untuk memverifikasi.
- **Hasil pencarian tidak sinkron setelah file `.md` diedit manual**: jalankan `sv reindex` untuk membangun ulang `index.db`.
- **Start-up pertama lambat di Windows**: Windows Defender dapat memindai binary Go yang tidak bertanda tangan saat pertama dijalankan; mengecualikan folder `sv.exe` di Windows Security mempercepat start-up.

---

## 9. Lisensi

MIT — lihat [LICENSE](LICENSE). Copyright (c) 2026 Putra Adi Jaya.
