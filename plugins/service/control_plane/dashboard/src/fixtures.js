export const initialNodes = [
  { id: 'kilo-demo', name: 'Kilo (demo)', platform: 'Linux', version: '1.21.0', connection: 'Online', lock: 'Menunggu unlock', sync: 'Antrean 2' },
  { id: 'termux-demo', name: 'Termux (demo)', platform: 'Android', version: '1.21.0', connection: 'Offline', lock: 'Terkunci', sync: 'Menunggu koneksi' },
];

export const pages = [
  ['ringkasan', 'Ringkasan', 'Ikhtisar kesehatan node, persetujuan dan salinan terakhir.'],
  ['node', 'Node', 'Status koneksi, kunci dan sinkronisasi dipisahkan untuk tiap perangkat.'],
  ['persetujuan', 'Persetujuan', 'Tinjau satu permintaan unlock. Tidak ada setujui semua.'],
  ['sinkronisasi', 'Sinkronisasi', 'Lihat antrean dan tinjau konflik tanpa kehilangan versi lain.'],
  ['data', 'Data bersama', 'Pilih isi SQLite dan lihat apa yang akan dibawa.'],
  ['enkripsi', 'Enkripsi', 'Pemisahan antara Core, Secure Exchange dan kunci data sync.'],
  ['connector', 'Connector', 'Bandingkan kondisi aktual dan konfigurasi yang dituju.'],
  ['backup', 'Backup', 'Tinjau cakupan, uji restore dan tujuan pemulihan.'],
  ['audit', 'Audit & keamanan', 'Riwayat tindakan demo tanpa nilai rahasia.'],
];
