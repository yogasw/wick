# Dashboard Wick Control Plane

Prototipe Svelte tanpa koneksi backend. Seluruh data adalah fixture dan semua
tindakan hanya berlaku dalam satu sesi browser, tanpa penyimpanan atau API.

```sh
npm ci
npm run dev
npm test
npm run build
npx playwright install chromium
npm run e2e
```

Tersedia sembilan tampilan: Ringkasan, Node, Persetujuan, Sinkronisasi, Data
bersama, Enkripsi, Connector, Backup, dan Audit. Pada layar kecil navigasi utama
pindah ke bawah. Pilih tema sistem, terang, atau gelap dari toolbar.
Untuk latihan, coba pairing, persetujuan unlock, perbandingan konflik, empat
mode pemilih dataset, dan restore. Matikan kotak **Koneksi simulasi** untuk
menguji kondisi offline. Pengukuran ukuran adalah nilai sintetis sebelum
enkripsi; pratinjau belum memakai database atau kontrak API Wick.

Aktivasi R2, grant node, persetujuan nyata, restore produksi, dan konfigurasi
enkripsi belum tersedia di prototipe ini.
