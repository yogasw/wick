// Verified ciphertext throughput, not a network bandwidth speed test.
export function formatVerifiedRate(bytesPerSecond: number) {
  if (!Number.isFinite(bytesPerSecond) || bytesPerSecond <= 0) return 'Measuring…';
  const bits = bytesPerSecond * 8;
  return bits >= 1_000_000
    ? `${(bits / 1_000_000).toFixed(2)} Mbps`
    : `${(bits / 1_000).toFixed(1)} Kbps`;
}
export function formatRemaining(seconds: number) {
  if (!Number.isFinite(seconds) || seconds < 0) return 'Measuring…';
  const minutes = Math.max(1, Math.ceil(seconds / 60));
  return minutes >= 60 ? `~${Math.floor(minutes / 60)} h ${minutes % 60} min` : `~${minutes} min`;
}
