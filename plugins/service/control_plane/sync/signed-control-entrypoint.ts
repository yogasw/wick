// Intermediate migration: reuse the existing authority's five DO exports and
// receipt/signing code. Existing namespace IDs and signing pins stay intact.
export * from './consolidated-control-entrypoint.ts';
export * from './compact-signing-entrypoint.ts';
