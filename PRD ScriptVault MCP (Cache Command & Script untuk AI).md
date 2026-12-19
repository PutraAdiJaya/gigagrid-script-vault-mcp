# PRD: ScriptVault MCP

*MCP server untuk menyimpan, mencari, dan menjalankan ulang command/script agar AI tidak perlu generate ulang. Nama “ScriptVault” hanya placeholder.*

**Status:** Final v1.0 · **Tanggal:** 18 Desember 2026

## 1. Latar Belakang & Masalah

Setiap kali AI agent mengerjakan tugas berulang (build, deploy, migrasi data, bersih-bersih log, query rutin), ia sering menulis ulang script yang hampir sama. Akibatnya:

- **Boros token output.** Script ditulis dari nol setiap sesi. Token output lebih mahal dan lebih lambat daripada input.
- **Tidak konsisten.** Script hari ini sedikit berbeda dari kemarin, sehingga hasilnya bisa berbeda dan bug muncul lagi.
- **Berisiko.** Command yang digenerate ulang bisa salah flag atau salah path, apalagi untuk operasi destruktif.
- **Tidak ada memori.** Script yang sudah teruji hilang saat sesi berakhir.

Solusi yang ada (Nash MCP, code-mode, Code Executor MCP, slash commands Claude Code) sudah menyelesaikan sebagian, tetapi masih ada celah: pencarian hemat konteks, parameterisasi bertipe, keamanan eksekusi, dan pengukuran penghematan token yang nyata.

## 2. Tujuan dan Non-Tujuan

### Tujuan

1. AI memanggil script tersimpan lewat **nama + argumen**, bukan menulis ulang kodenya.
2. Overhead konteks MCP **sekecil mungkin**, yaitu tidak memuat seluruh library ke prompt.
3. Eksekusi **aman secara default**: sandbox, konfirmasi untuk operasi berbahaya, dan secret tidak pernah terlihat oleh AI.
4. **Terukur**: pengguna bisa melihat berapa token dan biaya yang dihemat.
5. Library bisa diedit, di-versi, dan dibagikan sebagai file biasa (git-friendly).

### Non-Tujuan (v1)

- Bukan CI/CD atau workflow engine penuh.
- Bukan marketplace publik (cukup import/export).
- Bukan pengganti MCP lain; server ini bisa membungkus atau memanggil MCP lain di versi berikutnya.
- Tidak ada UI grafis: library dikelola lewat CLI (`sv list`, `sv show`, `sv stats`) dan file biasa.

## 3. Target Pengguna

| Persona | Kebutuhan |
| --- | --- |
| Developer solo (utama) | Otomasi tugas harian di lokal dengan biaya token rendah |
| Tim kecil | Berbagi library script yang sama lewat git |
| Power user AI agent | Mengurangi biaya pada tugas berulang di banyak sesi |

## 4. Konsep Inti

Satu **entry** = satu script yang bisa dipanggil ulang.

```yaml
name: cleanup-docker
description: Hapus container berhenti, image dangling, dan volume tak terpakai
tags: [docker, maintenance]
runtime: bash        # bash | powershell | python | node
risk: medium         # low | medium | high
params:
  - name: older_than
    type: string
    default: "24h"
    description: Batas umur resource yang dihapus
secrets: []          # nama secret, nilainya tidak pernah dikirim ke AI
version: 3
stats: { runs: 41, last_run: 2026-12-17, tokens_saved_est: 38000 }
---
#!/usr/bin/env bash
docker container prune -f --filter "until=${older_than}"
docker image prune -f
```

Penyimpanan: folder `~/.scriptvault/` berisi file `.md` atau `.yaml` per script, ditambah indeks SQLite (FTS5) untuk pencarian. Format file bisa dibaca dan diedit manusia, serta aman untuk git.

## 5. Kebutuhan Fungsional

### 5.1 MCP Tools

Jumlah tool sengaja **sedikit** karena definisi tool memakan konteks di setiap request.

| Tool | Fungsi | Output |
| --- | --- | --- |
| `sv_search(query, tags?, limit=5)` | Cari script (FTS + tag) | Daftar ringkas: name, description satu baris, risk |
| `sv_run(name, args?, dry_run?)` | Jalankan script tersimpan | Output terpotong + exit code + run\_id |
| `sv_exec(command, runtime?, cwd?, timeout?)` | Jalankan command CLI sekali pakai lewat runner yang sama | Output terpotong + exit code + saran menyimpan |
| `sv_get(name, section?)` | Lihat metadata atau kode | Hanya bagian yang diminta |
| `sv_save(name, description, code, params, risk, tags, aliases?)` | Simpan script baru atau versi baru | Konfirmasi + versi |
| `sv_manage(action, name)` | delete, deprecate, rollback, export | Status |
| `sv_output(run_id, range)` | Ambil bagian output yang terpotong | Potongan log |

### 5.2 Alur yang Diharapkan

1. AI menerima tugas, lalu memanggil `sv_search("bersihkan docker")`.
2. Jika ada kecocokan tinggi, AI memanggil `sv_run("cleanup-docker", {older_than: "48h"})`.
3. Jika tidak ada, AI menulis script baru, menjalankannya, lalu **memanggil `sv_save`** jika berhasil dan layak dipakai ulang.
4. Jika script gagal, AI memakai `sv_get` untuk melihat kode, memperbaikinya, lalu `sv_save` sebagai versi baru.

### 5.3 Parameterisasi

- Parameter bertipe (string, number, bool, enum, path) dengan validasi sebelum eksekusi.
- Argumen diteruskan sebagai **environment variable atau argumen terstruktur**, bukan string yang ditempel ke shell, untuk mencegah injection.
- Nilai default dan deskripsi singkat per parameter.

### 5.4 Pengelolaan Output

- Batas default 2.000 karakter per run. Sisanya disimpan di disk dan diambil lewat `sv_output`.
- Mode ringkas: hanya exit code dan N baris terakhir jika sukses; stderr penuh jika gagal.
- Script boleh menulis blok `##SV_SUMMARY##` yang akan menjadi output utama.

### 5.5 Versi & Siklus Hidup

- Setiap simpan membuat versi baru; rollback satu perintah.
- Status: `active`, `deprecated`, `draft`.
- Script yang gagal terus-menerus otomatis ditandai agar AI tidak memakainya buta.

### 5.6 Observability

- Log run: waktu, argumen (secret disamarkan), durasi, exit code.
- Dasbor CLI: `sv stats` menampilkan jumlah run, perkiraan token yang dihemat, script paling sering dipakai, dan script yang tidak pernah dipakai.

### 5.7 Memastikan Semua Eksekusi Lewat MCP

MCP dipanggil oleh model, jadi protokol tidak bisa menjamin 100% bahwa setiap command lewat server ini; jaminan datang dari desain tool dan konfigurasi klien yang berlapis.

| Lapisan | Cara | Kekuatan |
| --- | --- | --- |
| Deskripsi tool dan field `instructions` server | Model diberi tahu: cari dulu dengan `sv_search`, jalankan dengan `sv_run`, command baru dengan `sv_exec` | Lemah (saran), dukungan tergantung klien |
| `CLAUDE.md` atau instruksi proyek | Aturan tertulis yang dibaca model di setiap sesi | Sedang |
| Hook `PreToolUse` pada Bash (Claude Code) | Memblokir Bash dan mengarahkan ke `sv_exec` | Kuat |
| `permissions.deny` untuk Bash | MCP menjadi satu-satunya jalur eksekusi | Paling kuat |

- **Satu pintu:** `sv_exec` menangani command CLI sekali pakai (cek versi, `git status`, dan sebagainya) dengan runner yang sama: risk level, timeout, pemotongan output, dan log. Jika command mirip script tersimpan atau sudah dijalankan tiga kali, responsnya menyarankan menyimpannya.
- **Pemasangan otomatis:** perintah `sv init` menulis hook, blok `CLAUDE.md`, dan opsi `permissions.deny` agar pengguna tidak mengatur manual.
- **Klien tanpa hook** (misalnya Claude Desktop): andalkan `instructions`, deskripsi tool, dan instruksi proyek; matikan tool shell bawaan jika klien mengizinkan.
- **Ukur:** log jumlah eksekusi lewat MCP dibanding percobaan Bash yang diblokir hook, sebagai adoption rate.

## 6. Kebutuhan Non-Fungsional

### 6.1 Keamanan (prioritas tinggi)

- **Risk level** per script. `high` (hapus data, deploy ke prod, `rm -rf`, `DROP`) selalu minta konfirmasi manusia lewat MCP elicitation; jika klien tidak mendukung elicitation, eksekusi **ditolak**.
- **Secret tidak pernah masuk ke konteks AI.** Script hanya mengacu nama secret; server menginjeksi nilainya saat eksekusi dan menyamarkannya dari output. Ini sejalan dengan ide MCP secret yang sedang kamu eksplorasi.
- **Sandbox bertingkat:** working directory terbatas, timeout wajib, opsi blokir jaringan, dan allowlist path.
- **Linting saat simpan:** deteksi pola berbahaya (`curl | bash`, `rm -rf /`, secret hardcoded) dan beri peringatan.
- **Integritas:** hash tiap versi; peringatan jika file diubah di luar server.
- Script dari import/komunitas berstatus `untrusted` sampai pengguna menyetujui.

### 6.2 Performa

- Pencarian < 50 ms untuk 10.000 script.
- Startup server < 1 detik.
- Overhead definisi tool di konteks: **target < 1.500 token** untuk seluruh server.

### 6.3 Kompatibilitas

- Windows, macOS, Linux (runtime PowerShell untuk Windows jadi prioritas).
- Transport stdio (utama) dan Streamable HTTP (opsional).
- Berfungsi di Claude Desktop, Claude Code, dan klien MCP lain.

## 7. Optimasi dari Pengalaman (Inti Penghematan Token)

Bagian ini yang menentukan apakah produk benar-benar menghemat atau malah menambah beban.

### 7.1 Jaga overhead konteks tetap kecil

- **Jangan kirim daftar script di definisi tool.** Taruh pencarian di dalam `sv_search`, bukan memasukkan 200 nama script ke deskripsi tool. Ini kesalahan paling umum.
- Deskripsi tool pendek dan tegas. Setiap kata dibayar di setiap request.
- Gabungkan tool yang jarang dipakai ke satu tool `sv_manage` dengan parameter `action`.

### 7.2 Hasil pencarian yang murah

- Kembalikan maksimal 5 hasil, masing-masing satu baris: `name | deskripsi | risk`. Jangan kembalikan kode.
- Sertakan skor kecocokan. Di atas ambang (mis. 0,8) AI boleh langsung `sv_run`; di bawahnya AI diminta memeriksa dengan `sv_get`.
- Gunakan FTS5 + tag dahulu. Embedding hanya jika FTS terbukti kurang akurat; embedding menambah dependensi dan kompleksitas.

### 7.3 Output singkat adalah penghematan terbesar

Dalam praktik, **output script yang panjang sering lebih mahal daripada kode script-nya**. Satu `npm install` atau `docker build` bisa menghasilkan ratusan baris yang masuk ke konteks dan ikut dibayar ulang di setiap giliran percakapan. Karena itu:

- Potong output secara default dan sediakan `sv_output` untuk detail.
- Saat sukses, kembalikan satu baris ringkasan.
- Saat gagal, kembalikan error saja (stderr, N baris terakhir), bukan seluruh log.

### 7.4 Biarkan AI memanggil, bukan membaca

- `sv_run` tidak perlu mengembalikan kode. AI cukup tahu nama, parameter, dan hasil.
- `sv_get` dengan parameter `section` (`meta`, `params`, `code`) supaya AI hanya membaca yang perlu.

### 7.5 Rendahkan biaya menyimpan

- `sv_save` menerima kode yang **sudah ditulis AI untuk tugas saat ini**, jadi tidak ada generate tambahan. Hindari alur yang meminta AI menulis ulang script hanya untuk disimpan.
- Auto-deteksi parameter: server menyarankan bagian yang bisa dijadikan parameter (path, nama, tanggal) sehingga AI tidak perlu merancang schema dari nol.
- Deduplikasi: sebelum menyimpan, cek kemiripan dengan script yang ada dan sarankan menimpa versi lama.

### 7.6 Perilaku AI perlu diarahkan

Tool saja tidak cukup; AI harus tahu kapan memakainya. Sediakan:

- Satu blok instruksi pendek untuk `CLAUDE.md` atau system prompt: *“Sebelum menulis script, panggil sv\_search. Jika script berhasil dan akan berguna lagi, simpan dengan sv\_save.”*
- Hook opsional (di Claude Code) yang mengingatkan pencarian sebelum menjalankan command shell panjang.

### 7.7 Hindari jebakan

- **Library terlalu besar tanpa kurasi** membuat hasil pencarian berisik dan AI memilih script yang salah. Sediakan `deprecated` dan statistik pemakaian untuk memangkas.
- **Script terlalu spesifik** (path atau nama hardcoded) jarang dipakai ulang. Linter sebaiknya menyarankan parameterisasi.
- **Menyimpan semuanya.** Hanya simpan script yang berhasil dan kemungkinan dipakai lagi. Tambahkan ambang minimal (mis. disimpan setelah sukses, atau setelah dipakai 2 kali).
- **Cache yang basah.** Script yang bergantung pada versi tool atau struktur proyek bisa usang. Simpan catatan lingkungan (OS, versi tool) dan tandai jika tidak cocok.

### 7.8 Pengukuran penghematan yang jujur

Perkiraan `tokens_saved` = token kode script (dihitung saat simpan) × jumlah pemakaian ulang − overhead panggilan (search + run). Tampilkan sebagai **perkiraan**, bukan angka pasti, dan laporkan juga overhead tool definition agar pengguna tahu titik impasnya.

## 8. Arsitektur

```
AI Client (Claude Desktop / Claude Code)
        │  MCP (stdio)
        ▼
  ScriptVault MCP Server
  ├─ Tool layer (7 tool)
  ├─ Search (SQLite FTS5)
  ├─ Store (file .md/.yaml + git)
  ├─ Runner (sandbox, timeout, secret injection, output truncation)
  ├─ Policy (risk level, elicitation, linter)
  └─ Telemetry (run log, token estimate)
```

Stack: **Go**, dirilis sebagai satu binary statis lewat GitHub Releases, winget, scoop, dan Homebrew. Alasan dan perbandingannya ada di bab 12.

## 9. Metrik Keberhasilan

| Metrik | Target MVP |
| --- | --- |
| Overhead token tool definition | < 1.500 token |
| Hit rate pencarian (script yang tepat di 3 teratas) | ≥ 85% |
| Pengurangan token output pada tugas berulang | ≥ 50% |
| Insiden eksekusi destruktif tanpa konfirmasi | 0 |
| Waktu dari instal sampai script pertama tersimpan | < 5 menit |

## 10. Roadmap

**MVP (2–3 minggu)**

- Store file + indeks FTS5, tool `search`, `run`, `get`, `save`
- Parameter bertipe, timeout, pemotongan output, risk level + konfirmasi
- CLI `sv stats` sederhana

**v1.1**

- Versi + rollback, `sv_output`, linter, deduplikasi
- Injeksi secret (terintegrasi dengan ide MCP secret)
- Sandbox lebih ketat (blokir jaringan, allowlist path)

**v1.2**

- Import/export dan sinkron git, status `untrusted`
- Saran parameterisasi otomatis
- Memanggil tool MCP lain dari dalam script

**Nanti**

- Sinkron tim dan template komunitas

## 11. Risiko

| Risiko | Dampak | Mitigasi |
| --- | --- | --- |
| AI tidak memanggil `sv_search` sebelum menulis | Penghematan hilang | Instruksi di CLAUDE.md, hook, deskripsi tool yang jelas |
| Overhead tool melebihi penghematan | Produk kontraproduktif | Batas < 1.500 token, ukur di CI |
| Eksekusi script berbahaya | Kehilangan data | Risk level, elicitation, sandbox, linter |
| Library berantakan | Hasil salah | Kurasi, deprecate, statistik, deduplikasi |
| Kompetitor sudah ada (Nash, code-mode) | Diferensiasi lemah | Fokus pada keamanan, pengukuran token, dan overhead minimal |

## 12. Keputusan dan Rekomendasi Stack

Stack yang dipilih adalah Go, Windows menjadi target utama dengan dukungan macOS dan Linux, dan produk ini gratis serta open source.

| Topik | Keputusan | Alasan singkat |
| --- | --- | --- |
| Stack | Go (rekomendasi) | Satu binary statis, startup cepat, SDK resmi stabil, cross-compile mudah |
| Platform | Windows utama; macOS dan Linux didukung | CI tiga OS sejak MVP; runtime PowerShell, cmd, dan bash/sh |
| Pencarian | FTS5 + tag + alias dari AI; embedding ditunda | Tanpa dependensi model; embedding hanya jika hit rate kurang |
| Paket | Produk terpisah dari MCP database dan MCP secret | Siklus rilis dan risiko keamanan berbeda; integrasi lewat nama secret |
| Model bisnis | Gratis, open source | Lisensi MIT atau Apache-2.0 disarankan |

### Perbandingan stack

| Aspek | Go | .NET (Native AOT) | TypeScript |
| --- | --- | --- | --- |
| Distribusi | Satu binary statis, sekitar 10–20 MB (perkiraan) | Satu binary AOT, sekitar 10–30 MB (perkiraan); tanpa AOT butuh runtime .NET | Butuh Node.js; dijalankan lewat `npx` |
| Startup | Puluhan milidetik | Puluhan hingga ratusan milidetik | Ratusan milidetik; `npx` pertama kali bisa beberapa detik |
| SDK MCP resmi | Ada, rilis stabil v1.x | Ada (C# SDK) | Paling matang |
| Mematikan proses saat timeout (Windows) | Perlu kode Job Object | Bawaan: `Kill(entireProcessTree: true)` | Perlu pustaka atau `taskkill` |
| SQLite | `modernc.org/sqlite`, tanpa cgo | `Microsoft.Data.Sqlite` | `better-sqlite3` (binary native per OS) |
| Keahlian pengembang saat ini | Perlu belajar | Sudah dikuasai | Perlu dicek |

Verifikasi FTS5 aktif pada build pertama di ketiga OS. SDK Go resmi sudah stabil; rilis terbaru yang terlihat adalah v1.7.0 ([go-sdk releases](https://github.com/modelcontextprotocol/go-sdk/releases)).

Rekomendasi: **Go**, karena server stdio dijalankan ulang oleh setiap sesi klien sehingga startup dan satu binary tanpa dependensi sangat berpengaruh. Runner-up: .NET Native AOT, jika kecepatan pengembangan awal lebih penting daripada distribusi.

### Celah saat dijalankan (Windows dahulu)

- **Mematikan proses saat timeout.** Di Windows, anak proses sering tetap hidup. Go memerlukan Job Object lewat `golang.org/x/sys/windows`; di Linux dan macOS cukup process group.
- **Shell dan encoding.** Tentukan runtime secara eksplisit (`pwsh` atau `powershell -NoProfile`), paksa UTF-8, dan tangani execution policy. Argumen dikirim terstruktur, bukan disusun menjadi string shell.
- **Stdout milik protokol.** Server stdio tidak boleh mencetak apa pun selain pesan MCP; output script ditangkap dan log dikirim ke stderr.
- **Timeout klien.** Banyak klien membatasi waktu per panggilan tool; periksa nilainya per klien. Run panjang dijalankan asinkron dan hasilnya diambil lewat `run_id`.
- **Antivirus dan SmartScreen.** Binary yang tidak ditandatangani sering memicu peringatan di Windows; siapkan penandatanganan kode dan distribusi lewat winget atau scoop.
- **Sandbox terbatas di Windows.** Tidak ada padanan mudah untuk namespace Linux; MVP memakai direktori kerja terbatas, Job Object, environment bersih, dan denylist, dan dokumentasi harus jujur soal batasnya.
- **Tanpa cgo.** Pakai SQLite pure Go agar cross-compile ke tiga OS tetap satu perintah.

### Embedding: kapan ditambah

- MVP memakai FTS5 + tag + alias. Saat `sv_save`, AI menambahkan 3–5 kata kunci atau sinonim; biayanya beberapa token dan kualitas pencarian naik tanpa embedding.
- Pantau hit rate top-3 dari log. Jika di bawah 85% setelah sekitar 100 script, tambahkan embedding sebagai plugin opsional (model kecil lokal) yang digabung dengan FTS5.
- Embedding tidak menjadi default karena menambah ukuran dan waktu startup serta merusak janji satu binary.
