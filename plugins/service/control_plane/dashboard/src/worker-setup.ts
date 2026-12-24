import type { OwnerInfrastructure } from './owner-client.ts';
// Source locations and installation guidance for Wick's reviewed deployment
// contract. These describe roles, not an account-wide Worker inventory.
export const sourceRepository = 'https://github.com/yogasw/wick';
export const sourceRoot = 'plugins/service/control_plane';

export const workerRoles = [
  {
    id: 'gate', label: 'Gate', defaultName: 'wick-control-plane-management',
    purpose: 'Owner dashboard, device API and Durable Object registry. This is the only Worker required for device pairing.',
    config: 'worker/wrangler.toml', source: 'worker/src/index.ts', docs: 'worker/README.md',
    install: 'Build dashboard assets, configure the owner Access hostname and separate proof-v1 machine ingress, then deploy the management Worker. Preserve existing registry and routes.',
  },
  {
    id: 'signer', label: 'Private command signer', defaultName: 'wick-control-plane-private-command-signer',
    purpose: 'Signs scoped remote command proposals. Kept private so the internet-facing Gate never holds the signing key.',
    config: 'worker/wrangler.command-signer.toml', source: 'worker/src/private-command-signer.ts', docs: 'worker/private-command-signer.md',
    install: 'Deploy without public routes or preview URLs. Provision the signer-only COMMAND_SIGNING_JWK secret and owner Access settings; verify the public key pin. Review before binding COMMAND_SIGNER to PrivateCommandSigner. A signature alone does not authorize execution.',
  },
  {
    id: 'kms', label: 'KMS / approval Worker', defaultName: 'wick-control-plane-kms',
    purpose: 'Provides the private key-approval and revocation foundation; deploying it does not activate remote key unlock.',
    config: 'kms/wrangler.toml', source: 'kms/worker.ts', docs: 'kms/README.md',
    install: 'Deploy privately with its own ApprovalState Durable Object. Review the private RPC scopes and revocation tests before binding only ManagementNodeRevoker as KMS_REVOKER. Never forward owner-approval RPC to the management or device gateway.',
  },
];

export function roleConfigured(role: string, infrastructure: OwnerInfrastructure|null|undefined) {
  if (!infrastructure) return null;
  if (role === 'gate') return infrastructure.registry === 'responding';
  if (role === 'signer') return infrastructure.commandSigner;
  if (role === 'kms') return infrastructure.kmsRevoker;
  return null;
}

export function deploymentBrief(infrastructure: OwnerInfrastructure|null|undefined) {
  const status = (id: string) => {
    const value = roleConfigured(id, infrastructure);
    return value === null ? 'Unknown; inspect bindings' : value ? 'Configured; verify runtime' : 'Not linked';
  };
  const lines = [
    'Review and prepare the missing Wick Control Plane Worker roles.',
    'Repository: ' + sourceRepository,
    'Source root: ' + sourceRoot,
    'Inspect the matching reviewed source revision, AGENTS.md and rollout contracts first.',
    '',
    'Current Gate configuration:',
    'Gate Worker: ' + (infrastructure?.workerName ?? 'not advertised'),
    'Owner dashboard: ' + (infrastructure?.dashboardOrigin ?? 'not advertised'),
    'Device API: ' + (infrastructure?.deviceOrigin ?? 'not configured'),
    'Workspace: ' + (infrastructure?.workspaceId ?? 'not advertised'),
    '',
    ...workerRoles.flatMap(role => [
      role.label + ': ' + status(role.id),
      '  Intended default Worker name: ' + role.defaultName,
      '  Config: ' + sourceRoot + '/' + role.config,
      '  Source: ' + sourceRoot + '/' + role.source,
      '  Guide: ' + sourceRoot + '/' + role.docs,
    ]),
    '',
    'For a new isolated deployment, read deploy.env.example and the project README, then run ./deploy.sh --dry-run from ' + sourceRoot + '.',
    'For an existing Gate, do not blindly run the full deployment script or create a second Gate. Inspect actual Cloudflare Worker names, bindings, Access config, deployment revisions and registry first.',
    'Prepare the missing private roles only, without public routes. Test proof, signer authorization and revocation in isolation; preserve the existing Gate registry, paired Wick devices, bindings and rollback version.',
    'Never copy secrets, Access assertions, private keys or pairing tokens into chat, a repo or the brief. Use the authorized secret store.',
    'Do not enable remote commands, remote key unlock, R2 sync, data upload or change the live Gate bindings until separately reviewed and explicitly approved.',
    'Report the planned deployment, exact source revision, role bindings, tests and rollback; request approval before live mutation.',
  ];
  return lines.join('\n');
}
