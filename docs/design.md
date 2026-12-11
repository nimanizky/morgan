# Morgan: desain backend

Backend keuangan pribadi. Satu database jadi sumber kebenaran; Claude, ChatGPT,
bot Telegram, dan dashboard cuma client.

## Prioritas

| P | Isi | Status |
|---|-----|--------|
| 0 | Transaksi otomatis dari inbox Gmail khusus + input lewat MCP | parser Jago, BCA CC, Jenius CC/QRIS jadi (termasuk pembatalan); GoPay nggak kirim email transaksi ke inbox ini |
| 1 | Saldo asli dari e-statement bulanan + cek manual | cek manual jadi, parser statement belum |
| 2 | Rekonsiliasi (flag selisih) dan sync ke Sheets (DB → Sheet saja) | selisih ke-flag; UI rekon dan worker sync belum |
| nanti | Dedup email merchant vs bank, portofolio, dashboard | tabel sudah ada |

## Keputusan

| Topik | Pilihan | Alasan |
|---|---|---|
| Bahasa | Go, satu service, dipisah per package | satu user; microservice cuma nambah kerjaan |
| API untuk AI | MCP (streamable HTTP) di `/mcp` | satu-satunya yang dimengerti Claude/ChatGPT |
| API untuk dashboard | Connect-RPC (protobuf, kompatibel gRPC) | dapet kontrak bertipe ala gRPC, tapi jalan di browser tanpa proxy. Ditambah pas dashboard dimulai |
| Database | Postgres 17 di Docker | siap produksi, constraint kuat, enak kalau nanti di k8s |
| Deploy | Docker Compose dulu, k3s di server Linux nanti | k8s nggak nambah apa-apa selama masih ngetes |
| Database di k8s? | Tidak. Tetap container/volume sendiri | stateful di k8s itu repot, backup lebih gampang di luar |
| Parsing email | Deterministik per pengirim, tanpa AI | angka uang nggak boleh ditebak |
| Uang | `BIGINT` rupiah | float bikin selisih |

## Model data

Double-entry: tiap transaksi punya minimal 2 posting yang totalnya 0
(dijaga trigger di database). Skema lengkap: `internal/adapter/repository/postgres/migrations/`.

| Kejadian | Posting |
|---|---|
| Kopi pakai kartu kredit | jenius-cc −42.000, expense:food +42.000 |
| Top up GoPay dari Jago | jago −500.000, gopay +500.000 |
| Bayar tagihan CC | bca −3.000.000, jenius-cc +3.000.000 |
| Saldo awal | equity:opening −x, akun +x |

Bayar tagihan bukan pengeluaran, jadi belanja kartu nggak kehitung dua kali.

## Alur email (P0)

1. Semua notifikasi bank/GoPay/kartu kredit di-forward (pakai filter Gmail) ke inbox khusus.
2. Email mentah disimpan di `inbound_messages`, jadi parser bisa diulang kapan aja.
3. Parser dipilih dari domain pengirim. Kalau ragu → `needs_review`, bukan transaksi ngawur.
4. Transfer antar akun sendiri yang kirim email dari dua sisi digabung jadi satu.

Gmail dibaca lewat API dengan scope **read-only**, tiap 5 menit, hanya dari
pengirim bank (`MORGAN_GMAIL_QUERY`). Email tanpa `dmarc=pass` masuk review.
File `.eml` di `inbox/` tetap bisa dipakai; email yang sama nggak dobel.

## Yang masih masuk review

- Jago "menerima sejumlah uang": emailnya nggak ada nominal.
- Uang masuk ke Kantong RDN dari Stockbit: belum diputuskan masuk akun mana.
- E-statement BCA (PDF berpassword).
- Reversal yang charge aslinya belum ada di database.

GoPay tersambung ke Jago dan motong saldonya langsung, jadi "transaksi melalui
GoPay" dari Jago dicatat sebagai pengeluaran dari akun `jago`.

Kartu debit Jago nggak nyebut merchant dan jam, jadi dipakai jam email masuk.

## Saldo

- Saldo hitungan = jumlah semua posting.
- Saldo asli = `balance_assertions` (e-statement, screenshot, ketik manual).
- Status: `ok`, `diff` (selisih, perlu rekon), `stale` (lama nggak dicek), `unchecked`.

Mulai dari kosong: isi saldo awal tiap akun dulu (`preview_transaction` kind
`opening`), kalau nggak semua cek bakal kelihatan selisih.

Nggak ada API resmi untuk nasabah perorangan yang gue andalkan di desain ini.
Jadi saldo = transaksi dari email + statement bulanan buat ngoreksi.

## Kartu kredit

- `credit_card_profiles`: tanggal cetak tagihan dan jarak ke jatuh tempo.
- `get_credit_card_status`: total utang, belanja siklus ini, tagihan, jatuh tempo, sisa hari.
- Angka tagihan diambil dari email tagihan kalau ada; kalau nggak, dihitung dari posting.

## Dedup Shopee vs bank (nanti, tapi sudah disiapkan)

Email order merchant masuk ke `merchant_orders` dan **tidak pernah** bikin
posting. Email bank/CC yang mencatat uangnya. Order cuma ditempel sebagai
detail kalau ada tepat satu charge dengan nominal sama dalam ±2 hari
(status `suggested`).

Kasus yang masih terbuka: satu checkout dipecah beberapa charge, bayar
sebagian pakai koin/voucher, dan saldo ShopeePay.

## MCP tools

| Baca | Tulis |
|---|---|
| `list_accounts`, `get_balances`, `list_transactions`, `get_credit_card_status` | `preview_transaction` → `confirm_transaction`, `record_balance_check`, `set_credit_card` |

Format input transaksi: `kind`, `account`, `to_account`, `amount`, `category`,
`merchant`, `description`, `date`, `idempotency_key`.

Hati-hati: transaksi yang diketik lewat MCP **dan** datang juga lewat email
(selain transfer) bakal dobel. Belum ada deteksinya.

## Keamanan dan akses dari luar

- Default cuma listen di `127.0.0.1`. Tanpa token, server nolak listen di alamat lain.
- Claude Code / client lokal: header `Authorization: Bearer <token>`.
- **Claude.ai dan ChatGPT di web butuh OAuth.** Header statis di Claude masih
  beta untuk sebagian organisasi, dan developer mode ChatGPT hanya OAuth atau
  tanpa auth. Jadi sebelum dibuka lewat Tailscale Funnel, tambah OAuth.
  Jangan pernah Funnel tanpa auth.
- Sumber: [Claude](https://claude.com/docs/connectors/building/authentication),
  [ChatGPT](https://developers.openai.com/api/docs/guides/developer-mode).

## Migrasi dari chief-of-staff

1. Import tabel `receipts` lama → `transactions` (`payment_method` → akun).
2. Import data wealth dari Sheet → `balance_assertions` / `valuations`.
3. Arahkan bot Telegram ke MCP Morgan.
4. Matikan `finance-service` setelah stabil. Cicilan paling akhir.

## Urutan berikutnya

1. Login Gmail (kode sudah jadi, tinggal bikin OAuth client).
2. Parser e-statement (PDF BCA berpassword) dan template yang masih `needs_review`.
3. Worker sync ke Sheets.
4. Import data lama, OAuth, Funnel.
5. Dashboard (Connect-RPC), upload e-statement, rekonsiliasi.
