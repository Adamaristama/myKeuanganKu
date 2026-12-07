# My Keuangan

Aplikasi pencatat keuangan pribadi berbasis **Bot Telegram** dan **Dashboard Web server-side** dalam satu binary Go statis (tanpa Docker, tanpa API LLM, dan tanpa CDN/JavaScript eksternal). Dirancang untuk berjalan ringan di perangkat ARM64 (Armbian) dengan penyimpanan **SQLite mode WAL** dan akses dashboard privat melalui jaringan **Tailscale**.

---

## Cara Kerja Sistem

1. **Pencatatan via Telegram (Long-Polling):**
   - Bot terhubung ke Telegram API menggunakan long-polling (tanpa webhook dan tanpa membuka port publik).
   - Setiap pesan masuk disaring secara ketat berdasarkan **Chat ID grup**, **Message Thread ID topik**, dan **User ID pemilik**. Pesan dari user/topik/grup lain langsung diabaikan.
   - Pesan teks biasa diproses oleh **parser deterministik** (`regexp` + kamus kategori SQLite/YAML) tanpa memanggil layanan AI/LLM eksternal, lalu disimpan ke SQLite jika valid. Jika format salah, bot membalas dengan alasan spesifik dan contoh format yang benar.

2. **Penyimpanan Lokal (SQLite WAL):**
   - Seluruh data akun, kategori, transaksi, pengeluaran tetap, pinjaman, dan sesi login disimpan di satu berkas SQLite (`PRAGMA foreign_keys = ON`, mode `WAL`) menggunakan driver pure-Go tanpa CGO.

3. **Dashboard Web Server-Side (Tailscale-Only):**
   - Server `net/http` hanya mengikat alamat IP Tailscale (`TAILSCALE_BIND_ADDR`) atau loopback—tidak pernah diekspos ke internet publik.
   - Seluruh template HTML, CSS, dan grafik SVG dirender di server dan ditanam langsung ke binary (`embed`), sehingga ringan dan bebas ketergantungan pihak ketiga.

4. **Penjadwal Pengingat Harian (`07.00 WIB`):**
   - Setiap pukul `07.00` zona waktu `Asia/Jakarta`, penjadwal memeriksa pengeluaran tetap yang jatuh tempo dan pinjaman/piutang yang memasuki `H-1` tanggal penagihan, lalu mengirim notifikasi ke topik Telegram target.

---

## Fitur Utama (v1.1)

### 1. Bot Telegram & Parser Transaksi
- **Format Pesan Transaksi:**
  ```text
  nama - nominal - kategori [- waktu [- akun]]
  ```
  - **3 ruas** (`nama - nominal - kategori`): `waktu` otomatis sekarang (`Asia/Jakarta`), `akun` otomatis akun default.
  - **4 ruas** (`nama - nominal - kategori - waktu`): `akun` otomatis akun default.
  - **Ruas kosong** (`nama - nominal - kategori - - akun`): `waktu` otomatis sekarang, `akun` sesuai yang ditulis.
  - **Pencocokan akun parsial unik:** misalnya `"bca"` otomatis cocok dengan akun `"BCA"` selama tidak ambigu.
  - **Arah transaksi otomatis:** ditentukan dari kategori (`masuk`, `keluar`, atau `tabungan_investasi`).
- **Format Nominal yang Didukung:**
  - `300rb`, `9jt`, `2,5jt`, `25.000`, `1.250.000`
- **Format Waktu yang Didukung (`Asia/Jakarta`):**
  - `hari ini`, `kemarin`, `tanggal <D>` (bulan berjalan), `DD/MM/YYYY`, `YYYY-MM-DD`
- **Perintah Bot (mendukung `/perintah` dan `/perintah@namabot`):**
  - `/bantuan` — Menampilkan panduan format pesan dan daftar perintah.
  - `/rekap` — Menampilkan ringkasan pemasukan, pengeluaran, tabungan/investasi, dan sisa pendapatan bulan berjalan.
  - `/bayar <id>` — Mengonfirmasi pembayaran pengeluaran tetap bulan berjalan (alternatif tombol inline).
  - `/undo` — Menghapus transaksi terakhir yang dicatat.
  - `/hapus <id>` — Menghapus transaksi tertentu berdasarkan ID.

### 2. Dashboard Web & Halaman Kelola (CRUD)
- **Keamanan Dashboard:**
  - Login kata sandi tunggal (`bcrypt`) tanpa username.
  - Cookie sesi `HttpOnly` berlaku 7 hari, proteksi CSRF HMAC-SHA256 pada seluruh aksi `POST`, pembatasan laju percobaan login, dan header CSP ketat.
- **Dashboard Bulanan (pemilih bulan):**
  - 4 kartu ringkasan: **Total Pemasukan**, **Total Pengeluaran**, **Total Tabungan & Investasi**, dan **Sisa Pendapatan**.
  - Grafik garis arus kas harian (SVG server-side).
  - Grafik batang perbandingan masuk/keluar per akun (SVG server-side).
  - Grafik pie proporsi pengeluaran & pemasukan per kategori (SVG server-side).
  - Tabel realisasi vs budget per kategori.
  - Daftar pinjaman/piutang belum lunas dan pengeluaran tetap jatuh tempo.
- **Halaman Kelola Penuh (CRUD):**
  - **Transaksi** (filter bulan/kategori/akun, tambah, edit, hapus)
  - **Akun** (kelola akun & akun default)
  - **Kategori** (pemasukan, pengeluaran, tabungan/investasi, budget bulanan & warna opsional)
  - **Pengeluaran Tetap** (jadwal bulanan & status per periode)
  - **Pinjaman** (pencatatan pinjaman, tanggal tagih, dan riwayat pembayaran sebagian/lunas)

### 3. Sistem Pengingat Harian (`07.00 WIB`)
- **Pengeluaran Tetap:** Mengirim pengingat dengan tombol inline **`[Sudah Dibayar]`**, **`[Lewati Bulan Ini]`**, dan **`[Tunda Besok]`**. Transaksi **hanya** dicatat setelah dikonfirmasi (`[Sudah Dibayar]` atau `/bayar <id>`). Tanggal jatuh tempo `31` otomatis menyesuaikan ke hari terakhir pada bulan yang lebih pendek (mis. 28/29 Februari).
- **Pinjaman / Piutang:** Mengirim pengingat kepada pemilik pada `H-1` tanggal penagihan.

---

## Konfigurasi `.env`

Salin `.env.example` menjadi `.env` langsung di server (jangan pernah commit `.env` ke Git) dan isi variabel berikut:

| Variabel | Wajib | Keterangan |
|---|---|---|
| `TELEGRAM_BOT_TOKEN` | Ya | Token bot dari BotFather |
| `TELEGRAM_ALLOWED_USER_ID` | Ya | User ID Telegram pemilik (angka positif) |
| `TELEGRAM_CHAT_ID` | Ya | Chat ID grup Telegram target |
| `TELEGRAM_MESSAGE_THREAD_ID` | Ya | Thread ID topik forum target |
| `DASHBOARD_PASSWORD_HASH` | Ya | Hash `bcrypt` (cost >= 10) untuk login dashboard |
| `TAILSCALE_BIND_ADDR` | Ya | Alamat bind `ip:port` khusus Tailscale (`100.64.0.0/10` atau `fd7a:115c:a1e0::/48`) atau loopback |
| `DB_PATH` | Opsional | Path berkas SQLite (default `my-keuangan.db`; disarankan `/opt/my-keuangan/data/my-keuangan.db` di server) |
| `SEED_CONFIG_PATH` | Opsional | Path YAML seed awal (salin dari `config/seed.example.yaml`) |

> **Catatan `SEED_CONFIG_PATH`:** Cukup aktifkan saat inisialisasi awal agar akun & kategori contoh terbentuk. Setelah menyesuaikan atau menghapus akun/kategori di dashboard, kosongkan `SEED_CONFIG_PATH` (atau hapus item dari file seed lokal) agar item bawaan tidak ditambahkan kembali pada restart berikutnya.

### Membuat `DASHBOARD_PASSWORD_HASH`
Gunakan flag bawaan `--hash-password` secara **interaktif** (direkomendasikan agar kata sandi tidak masuk riwayat shell):

```bash
./my-keuangan --hash-password
```

> **Catatan `systemd`:** `EnvironmentFile=` di `systemd` membaca karakter `$` pada hash bcrypt secara literal. Jika menguji lewat shell biasa, bungkus nilai hash dengan tanda kutip tunggal `'...'`.

---

## Build Cross-Compile ARM64 Statis

Di mesin kerja (Windows PowerShell):

```powershell
$env:GOOS="linux"; $env:GOARCH="arm64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o bin/my-keuangan-linux-arm64 ./cmd/my-keuangan
Get-FileHash -Algorithm SHA256 bin/my-keuangan-linux-arm64
```

Di Linux/macOS:

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/my-keuangan-linux-arm64 ./cmd/my-keuangan
sha256sum bin/my-keuangan-linux-arm64
```

---

## Deploy & Update Aman di Server Linux (Armbian ARM64)

1. **Persiapan awal (sekali saja di server):**
   ```bash
   sudo useradd --system --no-create-home --shell /usr/sbin/nologin mykeuangan
   sudo mkdir -p /opt/my-keuangan/data /opt/my-keuangan/config
   sudo chown -R mykeuangan:mykeuangan /opt/my-keuangan
   ```
   Salin `.env.example` ke `/opt/my-keuangan/.env` (`chmod 600`), salin `config/seed.example.yaml` ke `/opt/my-keuangan/config/seed.yaml` bila ingin memakai seed awal, dan salin `deploy/my-keuangan.service.example` ke `/etc/systemd/system/my-keuangan.service`:
   ```bash
   sudo chmod 600 /opt/my-keuangan/.env
   sudo chown mykeuangan:mykeuangan /opt/my-keuangan/.env
   sudo systemctl daemon-reload
   sudo systemctl enable my-keuangan
   ```

2. **Unggah & ganti binary secara aman (pola `.new` -> `stop` -> `mv` -> `start`):**
   ```bash
   # Dari mesin kerja:
   scp bin/my-keuangan-linux-arm64 <USER_SERVER>@<HOST_SERVER>:/opt/my-keuangan/my-keuangan.new
   ```
   ```bash
   # Di server:
   sha256sum /opt/my-keuangan/my-keuangan.new
   sudo systemctl stop my-keuangan
   sudo mv /opt/my-keuangan/my-keuangan.new /opt/my-keuangan/my-keuangan
   sudo chmod 755 /opt/my-keuangan/my-keuangan
   sudo chown mykeuangan:mykeuangan /opt/my-keuangan/my-keuangan
   sudo systemctl start my-keuangan
   sudo systemctl status my-keuangan --no-pager
   sudo journalctl -u my-keuangan -n 30 --no-pager
   ```

---

## Peringatan Keamanan
- **Tailscale-Only:** `TAILSCALE_BIND_ADDR` wajib diarahkan ke alamat IP Tailscale perangkat (atau loopback bila di balik Tailscale Serve). **Jangan pernah** mengekspos port dashboard ke internet publik atau `0.0.0.0`.
- **Zero-Secret:** Jangan pernah menyimpan `.env`, berkas database `*.db`, atau kredensial di repositori Git.
