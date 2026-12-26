// Bounded local permit-row metadata shared by private Join authority and the
// authenticated owner view. It conveys no restore authorization or live proof.
export const joinRestoreRowObservations=['absent','recorded-unexpired','recorded-expired','recorded-preview','revoked','invalid'] as const;
export type JoinRestoreRowObservation=typeof joinRestoreRowObservations[number];
