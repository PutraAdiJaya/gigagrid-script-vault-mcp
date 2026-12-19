# Spesifikasi Teknis: ScriptVault MCP

*Kontrak implementasi turunan dari PRD ScriptVault MCP v1.0 · 18 Desember 2026 · Stack: Go*

Dokumen ini menetapkan perilaku persis tiap tool, format data, kebijakan risiko, alur runner, kode error, dan kriteria penerimaan MVP. Jika ada konflik dengan PRD, dokumen ini dipakai untuk implementasi dan PRD diperbarui.

## 1. Konvensi

- Transport: stdio. Server hanya menulis pesan MCP ke stdout; semua log ke stderr.
- Setiap tool mengembalikan structuredContent (JSON) dan satu teks ringkas yang bermakna sama. Kegagalan tool memakai `isError: true` dengan objek `{code, message, hint}`.
- Nama script: huruf kecil, angka, dan tanda hubung; 1 sampai 63 karakter; diawali huruf atau angka.
- Batas bawaan (dapat diubah di `config.toml`): output 2.000 karakter, timeout 60 detik (maksimum 3.600), argumen total 64 KB, kode script 256 KB.
- Waktu memakai UTC dengan format ISO 8601.
- Folder data: `.scriptvault` di direktori home pengguna (di Windows: profil pengguna). Dapat diganti dengan environment variable `SV_HOME`.

## 2. Penyimpanan

### 2.1 Struktur folder

| Path | Isi |
| --- | --- |
| `scripts/<name>.md` | Entry aktif: frontmatter YAML diikuti kode script |
| `versions/<name>/<n>.md` | Salinan setiap versi |
| `index.db` | Indeks SQLite; dapat dibangun ulang dari file dengan `sv reindex` |
| `runs/<run_id>.log` | Output penuh run (stdout dan stderr); dihapus otomatis setelah 14 hari |
| `config.toml` | Konfigurasi |

Sumber kebenaran adalah file. `index.db` hanya cache.

**Tidak ikut git.** Folder data berada di home pengguna, di luar repo proyek mana pun, sehingga tidak ikut `git push`. Jika `SV_HOME` diarahkan ke dalam repo, `sv doctor` memberi peringatan dan `sv init` menambahkan `.scriptvault/` ke `.gitignore`. `runs/` dan `index.db` tidak pernah diekspor karena log run bisa memuat data sensitif. Berbagi script dilakukan secara eksplisit lewat `sv_manage` dengan `export`, bukan sinkron otomatis.

### 2.2 Format entry

Isi setelah frontmatter adalah kode script apa adanya.

```yaml
---
name: cleanup-docker
description: Hapus container berhenti dan image dangling yang lebih tua dari batas umur
tags: [docker, maintenance]
aliases: [prune docker, bersihkan docker]
runtime: bash
risk: medium
params:
  - name: older_than
    type: string
    default: 24h
    pattern: ^[0-9]+[hm]$
secrets: []
env:
  os: [linux, macos, windows]
  requires: [docker]
version: 3
status: active
trust: trusted
---
docker container prune -f --filter until=$SV_ARG_older_than
docker image prune -f
```

| Field | Tipe | Wajib | Aturan |
| --- | --- | --- | --- |
| `name` | string | ya | Sesuai aturan nama; sama dengan nama file |
| `description` | string | ya | Maksimum 200 karakter; kalimat yang dicari AI |
| `tags` | daftar string | tidak | Maksimum 10 |
| `aliases` | daftar string | tidak | Maksimum 8; kata kunci dan sinonim untuk pencarian |
| `runtime` | enum | ya | `bash`, `sh`, `powershell`, `cmd`, `python`, `node` |
| `risk` | enum | ya | `low`, `medium`, `high` |
| `params` | daftar | tidak | `name`, `type` (`string`, `number`, `bool`, `enum`, `path`), `required`, `default`, `values` (untuk enum), `pattern`, `description` |
| `secrets` | daftar string | tidak | Nama secret yang diinjeksi (v1.1) |
| `env` | objek | tidak | `os` (daftar OS yang didukung) dan `requires` (tool yang harus ada di PATH) |
| `version` | integer | ya | Naik 1 setiap simpan |
| `status` | enum | ya | `active`, `deprecated`, `draft` |
| `trust` | enum | ya | `trusted`, `untrusted` |

Hash sha256 dari kode dihitung server dan tidak ditulis di file.

### 2.3 Skema SQLite

```sql
CREATE TABLE scripts (
  name TEXT PRIMARY KEY, description TEXT, runtime TEXT, risk TEXT,
  status TEXT, trust TEXT, version INTEGER, hash TEXT, path TEXT, updated_at TEXT
);
CREATE VIRTUAL TABLE scripts_fts USING fts5(
  name, description, tags, aliases, tokenize = 'unicode61 remove_diacritics 2'
);
CREATE TABLE runs (
  run_id TEXT PRIMARY KEY, kind TEXT, script_name TEXT, cmd_hash TEXT,
  args_redacted TEXT, exit_code INTEGER, status TEXT, duration_ms INTEGER,
  out_bytes INTEGER, truncated INTEGER, os TEXT, started_at TEXT
);
CREATE INDEX runs_cmd_hash ON runs(cmd_hash);
```

Peringkat pencarian memakai `bm25(scripts_fts, 10.0, 3.0, 5.0, 8.0)`, yaitu bobot untuk name, description, tags, dan aliases. Setiap token query diberi akhiran prefix.

## 3. Kontrak Tool

Tujuh tool. Deskripsi tool ditulis singkat karena dibayar di setiap request.

### 3.1 sv\_search

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `query` | string | ya | 1 sampai 200 karakter |
| `tags` | daftar string | tidak | Semua tag harus cocok |
| `limit` | integer | tidak | 1 sampai 10; bawaan 5 |
| `include_deprecated` | boolean | tidak | Bawaan false |

- **Output:** `results` (`name`, `description`, `runtime`, `risk`, `score` 0 sampai 1), `confident` (true jika hasil teratas bernilai minimal ambang kepercayaan, bawaan 0,8), `total`. Teks: satu baris per hasil.
- **Perilaku:** hanya script berstatus `active`; skor bm25 dinormalisasi ke rentang 0 sampai 1.
- **Error:** `invalid_args`.

### 3.2 sv\_run

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `name` | string | ya | Nama script |
| `args` | objek | tidak | Pasangan nama dan nilai sesuai `params` |
| `dry_run` | boolean | tidak | Bawaan false; mengembalikan command terurai tanpa eksekusi, secret disamarkan |
| `timeout_sec` | integer | tidak | Tidak boleh melebihi batas di config |
| `async` | boolean | tidak | Bawaan false; true mengembalikan `run_id` segera dengan status `pending` |

- **Output:** `run_id`, `status` (`ok`, `failed`, `timeout`, `pending`), `exit_code`, `duration_ms`, `output`, `truncated`, `total_bytes`.
- **Urutan pemeriksaan:** script ada, status `active`, `trust` adalah `trusted`, `env.os` dan `env.requires` cocok, argumen valid, kebijakan risiko lolos, lalu eksekusi (bab 5).
- **Error:** `not_found`, `deprecated`, `untrusted`, `requirement_missing`, `invalid_args`, `confirmation_denied`, `confirmation_unavailable`, `runtime_missing`, `path_not_allowed`.

### 3.3 sv\_exec

Pintu untuk command CLI sekali pakai, supaya semua eksekusi lewat runner yang sama.

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `command` | string | ya | Maksimum 8 KB |
| `runtime` | enum | tidak | Bawaan `powershell` di Windows, `sh` di macOS dan Linux |
| `cwd` | string | tidak | Harus berada di bawah `allowed_roots` |
| `timeout_sec` | integer | tidak | Bawaan 60 |
| `async` | boolean | tidak | Sama seperti `sv_run` |

- **Output:** sama dengan `sv_run`, ditambah `risk`, `suggest_save` (true jika hash command sudah berhasil dijalankan minimal 3 kali) dan `similar` (nama script tersimpan dengan kode identik).
- **Perilaku:** risiko adalah nilai tertinggi dari deteksi pola (bab 4). Hash dihitung dari sha256 command setelah spasi dinormalisasi. Command tidak pernah disimpan otomatis.
- **Error:** sama dengan `sv_run` kecuali yang khusus script.

### 3.4 sv\_get

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `name` | string | ya | Nama script |
| `section` | enum | tidak | `meta`, `params`, `code`, `all`; bawaan `meta` |
| `version` | integer | tidak | Bawaan versi aktif |

- **Output:** hanya bagian yang diminta. **Error:** `not_found`.

### 3.5 sv\_save

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `name` | string | ya | Sesuai aturan nama |
| `description` | string | ya | Maksimum 200 karakter |
| `code` | string | ya | Maksimum 256 KB |
| `runtime` | enum | ya | Lihat bab 2.2 |
| `params` | daftar | tidak | Lihat bab 2.2 |
| `risk` | enum | tidak | Dideteksi otomatis; nilai yang diberikan tidak boleh lebih rendah dari hasil deteksi |
| `tags` | daftar string | tidak | Maksimum 10 |
| `aliases` | daftar string | tidak | Maksimum 8; disarankan 3 sampai 5 kata kunci atau sinonim |
| `overwrite` | boolean | tidak | Bawaan false |

- **Output:** `name`, `version`, `hash`, `risk`, `warnings`, `similar`.
- **Lint:** rahasia yang ditulis langsung di kode (token API, kunci privat, password) memblokir penyimpanan. Pola lain hanya memberi peringatan: command yang dipipa ke shell, `rm -rf` pada path root atau variabel yang bisa kosong, dan path absolut milik satu mesin yang sebaiknya dijadikan parameter.
- **Duplikat:** jika hash kode sama dengan script lain, tidak dibuat entry baru dan nama script itu dikembalikan di `similar`.
- **Kepercayaan:** hasil `sv_save` berstatus `trusted`; risk `high` tetap meminta konfirmasi di setiap run. Script hasil import berstatus `untrusted` sampai disetujui manusia lewat `sv trust <name>` di CLI.
- **Error:** `invalid_name`, `exists`, `lint_blocked`, `too_large`.

### 3.6 sv\_manage

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `action` | enum | ya | `delete`, `deprecate`, `activate`, `rollback`, `export` |
| `name` | string | ya | Nama script |
| `version` | integer | tidak | Wajib untuk `rollback` |
| `path` | string | tidak | Wajib untuk `export`; harus di bawah `allowed_roots` |

- `delete` meminta konfirmasi lewat elicitation; tanpa elicitation ditolak dengan `confirmation_unavailable`.
- **Output:** `status` dan versi aktif. **Error:** `not_found`, `invalid_args`, `path_not_allowed`.

### 3.7 sv\_output

| Parameter | Tipe | Wajib | Keterangan |
| --- | --- | --- | --- |
| `run_id` | string | ya | Dari `sv_run` atau `sv_exec` |
| `offset` | integer | tidak | Bawaan 0 |
| `length` | integer | tidak | Bawaan 2.000; maksimum 20.000 |
| `stream` | enum | tidak | `stdout`, `stderr`, `both`; bawaan `both` |

- **Output:** `content`, `offset`, `next_offset`, `eof`. **Error:** `run_not_found`.

## 4. Kebijakan Risiko

Risiko akhir adalah nilai tertinggi dari risiko yang dideklarasikan script dan hasil deteksi pola.

| Level | Contoh | Aturan |
| --- | --- | --- |
| `low` | Perintah baca saja: `ls`, `git status`, cek versi | Langsung jalan |
| `medium` | Menulis file di cwd, install paket, `git commit` | Jalan dan dicatat di log |
| `high` | Lihat daftar di bawah | Konfirmasi manusia di setiap run |

Pola yang menghasilkan `high`: hapus rekursif pada path root atau variabel (`rm -rf`, `Remove-Item -Recurse -Force`, `rmdir /s`), `DROP`, `TRUNCATE`, `DELETE` tanpa `WHERE`, `git push --force`, `git reset --hard`, `format`, `diskpart`, `mkfs`, `dd of=/dev/`, `shutdown`, `kubectl delete`, `terraform destroy`, `reg delete`, `chmod -R 777`, dan command yang diunduh lalu dipipa ke shell.

Untuk `high`, server meminta konfirmasi lewat MCP elicitation. Jika klien tidak mendukung elicitation, eksekusi ditolak dengan `confirmation_unavailable`. Server tidak pernah menganggap diam sebagai persetujuan.

## 5. Alur Runner

1. **Pilih runtime.** Di Windows: `pwsh` jika ada, jika tidak `powershell` dengan `-NoProfile`. Di macOS dan Linux: `bash` atau `sh`. Runtime yang tidak ditemukan menghasilkan `runtime_missing`.
2. **Susun command.** Argumen dikirim sebagai environment variable `SV_ARG_<nama>` (di PowerShell dibaca lewat `$env:SV_ARG_<nama>`), tidak pernah ditempel ke string shell.
3. **Siapkan lingkungan.** Environment dibersihkan: hanya PATH, home, temp, locale, variabel `SV_*`, dan secret yang dideklarasikan script.
4. **Periksa direktori kerja.** `cwd` harus berada di bawah `allowed_roots`; jika tidak, `path_not_allowed`.
5. **Jalankan.** stdout dan stderr ditangkap ke `runs/<run_id>.log`, tidak diwariskan ke stdout server. Encoding dipaksa UTF-8 (PowerShell lewat `[Console]::OutputEncoding`, cmd lewat `chcp 65001`).
6. **Timeout.** Saat habis, seluruh pohon proses dimatikan: Job Object di Windows, process group di macOS dan Linux. Status menjadi `timeout`.
7. **Samarkan secret.** Setiap nilai secret di output diganti `***`.
8. **Potong output.** Sukses: blok `##SV_SUMMARY##` jika ada, jika tidak 20 baris terakhir, maksimum 2.000 karakter. Gagal: exit code ditambah 40 baris terakhir stderr, maksimum 2.000 karakter. `run_id` selalu disertakan.
9. **Catat run** ke tabel `runs` dengan argumen yang sudah disamarkan.

Run asinkron mengembalikan `run_id` segera; hasilnya diambil lewat `sv_output`. Mode ini dipakai untuk command yang diperkirakan melewati batas waktu per panggilan tool milik klien.

## 6. Kode Error

| Kode | Arti |
| --- | --- |
| `invalid_args` | Argumen tool tidak valid atau melanggar `params` |
| `invalid_name` | Nama script tidak sesuai aturan |
| `not_found` | Script tidak ada |
| `exists` | Nama sudah dipakai dan `overwrite` tidak diset |
| `deprecated` | Script berstatus `deprecated` atau `draft` |
| `untrusted` | Script belum disetujui manusia |
| `requirement_missing` | OS tidak cocok atau tool di `env.requires` tidak ada |
| `runtime_missing` | Runtime yang diminta tidak terpasang |
| `path_not_allowed` | Path di luar `allowed_roots` |
| `confirmation_denied` | Pengguna menolak konfirmasi |
| `confirmation_unavailable` | Butuh konfirmasi tetapi klien tidak mendukung elicitation |
| `lint_blocked` | Kode berisi pola yang memblokir penyimpanan |
| `too_large` | Melebihi batas ukuran |
| `run_not_found` | `run_id` tidak ada atau log sudah dihapus |
| `internal` | Kesalahan server; detail di stderr |

Setiap error menyertakan `hint` satu kalimat tentang langkah berikutnya bagi AI.

## 7. Konfigurasi

```toml
# config.toml
allowed_roots = ['~/projects', '~/work']
default_timeout_sec = 60
max_timeout_sec = 3600
max_output_chars = 2000
confidence_threshold = 0.8
suggest_save_after_runs = 3
log_retention_days = 14
extra_high_risk_patterns = []

[runtimes]
# Kosongkan untuk deteksi otomatis
powershell = ''
bash = ''
```

Tidak ada telemetri keluar. Semua statistik disimpan lokal.

## 8. CLI (di luar MCP)

| Perintah | Fungsi |
| --- | --- |
| `sv serve` | Menjalankan server MCP lewat stdio |
| `sv init` | Menulis hook Bash, blok `CLAUDE.md`, dan opsi `permissions.deny` untuk Claude Code |
| `sv hook-check` | Dipanggil hook Bash: keluar dengan kode 2 dan pesan arahan ke `sv_exec` atau `sv_search` |
| `sv list`, `sv show <name>` | Melihat library |
| `sv run <name>`, `sv save <name>` | Menjalankan dan menyimpan dari terminal |
| `sv trust <name>` | Menyetujui script berstatus `untrusted` |
| `sv stats` | Jumlah run, perkiraan token yang dihemat, script paling sering dan tidak pernah dipakai |
| `sv reindex` | Membangun ulang `index.db` dari file |
| `sv doctor` | Memeriksa runtime, izin folder, konfigurasi klien, dan peringatan jika folder data berada di dalam repo git |

## 9. Kriteria Penerimaan MVP

| ID | Skenario | Hasil yang diharapkan |
| --- | --- | --- |
| T1 | `sv_search` dengan query yang cocok dengan nama script | Script di peringkat 1 dan `confident` true |
| T2 | Query berupa sinonim yang hanya ada di `aliases` | Script muncul di 3 teratas |
| T3 | Script berstatus `deprecated` | Tidak muncul kecuali `include_deprecated` true |
| T4 | Pencarian pada 10.000 script | p95 di bawah 50 ms |
| T5 | `sv_run` dengan argumen valid | `exit_code` 0, output tidak lebih dari 2.000 karakter, ada `run_id` |
| T6 | `sv_run` dengan argumen yang melanggar `pattern` | `invalid_args`, tidak ada proses dibuat |
| T7 | Argumen string berisi `; rm -rf /` | Diperlakukan sebagai data, tidak dieksekusi |
| T8 | `sv_run` dengan `dry_run` | Command terurai tanpa eksekusi, secret disamarkan |
| T9 | Script melebihi timeout | Proses dan semua anak proses mati di Windows, Linux, dan macOS; status `timeout` |
| T10 | Risk `high`, klien mendukung elicitation, pengguna menolak | `confirmation_denied` |
| T11 | Risk `high`, klien tanpa elicitation | `confirmation_unavailable`, tidak berjalan |
| T12 | `sv_exec` dengan `git status` | Risiko `low`, langsung jalan |
| T13 | `sv_exec` dengan `rm -rf ./build` | Risiko `high`, meminta konfirmasi |
| T14 | `sv_exec` dengan command yang sama berhasil 3 kali | `suggest_save` true pada run ke-3 |
| T15 | `sv_save` dengan token API tertulis di kode | `lint_blocked` |
| T16 | `sv_save` dengan nama yang sudah ada | Tanpa `overwrite`: `exists`; dengan `overwrite`: versi naik 1 dan versi lama tersimpan |
| T17 | `sv_save` dengan kode identik dengan script lain | Tidak ada entry baru; nama script lama di `similar` |
| T18 | `sv_manage` dengan `rollback` | Versi aktif kembali ke versi yang diminta |
| T19 | Script menghasilkan output 1 MB | Hanya maksimum 2.000 karakter dikembalikan; sisanya terbaca lewat `sv_output` dengan `offset` |
| T20 | Script mencetak teks yang menyerupai pesan JSON MCP | Klien tetap menerima pesan protokol yang valid |
| T21 | Output berisi nilai secret | Nilai tampil sebagai `***` |
| T22 | Output berhuruf Arab atau Jepang di PowerShell Windows | Terbaca benar sebagai UTF-8 |
| T23 | Ukuran definisi tujuh tool | Tidak lebih dari 1.500 token |
| T24 | Startup server dan CI | Startup di bawah 1 detik; CI hijau di Windows, macOS, dan Linux |
| T25 | `sv hook-check` menerima command Bash | Keluar dengan kode 2 dan pesan arahan ke `sv_exec` |

## 10. Urutan Implementasi MVP

1. Kerangka proyek Go, server stdio, penyimpanan file, indeks FTS5, serta `sv_search` dan `sv_get` (T1 sampai T4).
2. Runner: pemilihan runtime, argumen via environment, timeout dan pembunuhan pohon proses, pemotongan output, lalu `sv_run` (T5 sampai T9, T19 sampai T22).
3. `sv_save` dengan lint, duplikat, dan versi; `sv_manage` (T15 sampai T18).
4. Kebijakan risiko dan elicitation, lalu `sv_exec` (T10 sampai T14).
5. `sv_output`, `sv stats`, dan pengukuran ukuran definisi tool (T23).
6. `sv init` dan `sv hook-check` (T25), lalu CI tiga OS dan penandatanganan binary Windows (T24).
