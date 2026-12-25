import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';
import type { RegistrationView } from '../../kms/approvals.ts';

const workspace = 'test-workspace';
const pairedNode = {
  id: 'light-node', label: 'Light node', platform: 'linux',
  fingerprint: 'f'.repeat(43), createdAt: Date.now() - 60_000,
  lastSeen: Date.now(), revokedAt: null, version: 'fixture',
};
const otherNode = { ...pairedNode, id: 'kilo', label: 'Kilo' };
const revokedNode = { ...pairedNode, id: 'revoked', label: 'Archived device', revokedAt: Date.now() };
const pairingSetup = { workspaceId: workspace, deviceOrigin: 'https://device.example.test' };
const infrastructure = {
  workerName: 'gate-test', dashboardOrigin: 'https://gate.example.test',
  deviceOrigin: pairingSetup.deviceOrigin, workspaceId: workspace,
  registry: 'responding', commandSigner: true, kmsRevoker: true,
  snapshotRevoker: false, syncRequests: false, ownerPolicyStepUp: true,
  kmsRegistration: true, kmsRemoteRelease: true,
};
const keyId = 'a'.repeat(64);
const recipient = 'b'.repeat(64);
const bundle = 'c'.repeat(64);
const candidateProposal = {
  workspace, node: pairedNode.id, recipient, keyId, keyEpoch: 1,
  expectedGeneration: 0, bundles: { core: bundle },
};
const unlockProposal = {
  workspace, node: pairedNode.id, id: 'unlock-1', generation: 1, scope: 'core' as const,
  bundle, recipient, session: 'd'.repeat(64), keyId, keyEpoch: 1, decision: 'approved' as const,
};

async function registry(page: Page, mode: 'manage' | 'readonly' = 'manage', enabled = true) {
  await page.route('**/v1/nodes', route => route.fulfill({ json: {
    nodes: [otherNode, pairedNode, revokedNode], pairingSetup, mode,
    infrastructure: { ...infrastructure, kmsRegistration: enabled },
  }}));
  await page.route('**/v1/audit', route => route.fulfill({ json: { events: [] } }));
}

// Only the browser ceremony is mocked. Assert the exact public proposals
// sent despite the UI canonicalizing registration and policy readback.
test('device approval panel preserves exact registration, unlock and restart policy scope', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 820 });
  await registry(page);
  let view: RegistrationView = {
    candidate: { proposal: candidateProposal, expiresAt: Date.now() + 300_000 },
    registration: null,
  };
  const reads: string[] = [];
  const commits: Array<{ kind: string; proposal: unknown }> = [];
  await page.route('**/v1/owner/policy/kms-registration?*', route => {
    const id = new URL(route.request().url()).searchParams.get('node');
    reads.push(id ?? '');
    return route.fulfill({ json: id === pairedNode.id ? view : { candidate: null, registration: null } });
  });
  await page.addInitScript(() => {
    // Synthetic passkey assertion, never passed to a real Gate.
    Object.defineProperty(navigator.credentials, 'get', { value: async () => ({
      type: 'public-key', rawId: new Uint8Array([4]).buffer,
      response: {
        clientDataJSON: new Uint8Array([1]).buffer,
        authenticatorData: new Uint8Array([2]).buffer,
        signature: new Uint8Array([3]).buffer,
        userHandle: null,
      },
    }) });
  });
  await page.route('**/v1/owner/policy/challenge', route => route.fulfill({ json: {
    challenge: 'A'.repeat(43), rpId: '127.0.0.1',
    allowCredentials: [{ type: 'public-key', id: 'BA' }],
    userVerification: 'required', timeout: 45_000,
  }}));
  await page.route('**/v1/owner/policy/commit', route => {
    const { kind, proposal } = route.request().postDataJSON();
    commits.push({ kind, proposal });
    if (kind === 'kms-register') {
      expect(proposal).toEqual(candidateProposal);
      view = {
        candidate: null,
        registration: {
          generation: 1, recipient,
          scopes: [{ scope: 'core', keyId, keyEpoch: 1, bundle, mode: 'manual', expiresAt: null, revision: 0, remainingUses: 0 }],
          pending: [{ proposal: unlockProposal, expiresAt: Date.now() + 60_000 }],
        },
      };
      return route.fulfill({ json: { generation: 1 } });
    }
    if (kind === 'kms-manual') {
      expect(proposal).toEqual(unlockProposal);
      view.registration!.pending = [];
      return route.fulfill({ json: { approved: true } });
    }
    expect(kind).toBe('kms-unlock');
    const current = view.registration!.scopes[0];
    const next = current.mode === 'manual' ? 'auto' : 'manual';
    expect(proposal).toEqual({
      workspace, node: pairedNode.id, scope: 'core', recipient, bundle, generation: 1,
      keyId, keyEpoch: 1, mode: next, expiresAt: next === 'auto' ? expect.any(Number) : null, expectedRevision: current.revision,
    });
    const revision = current.revision + 1;
    view.registration!.scopes[0] = {
      ...current, mode: next, expiresAt: proposal.expiresAt, revision, remainingUses: next === 'auto' ? 128 : 0,
    };
    return route.fulfill({ json: { revision } });
  });
  await page.goto('/#security');
  await expect(page.getByText('Workspace registration is available.', { exact: false })).toBeVisible();
  await expect(page.getByRole('button', { name: /Approve registration|Approve unlock/ })).toHaveCount(0);
  await expect(page.getByRole('navigation', {name:'Workspace'}).getByRole('link',{name:'Devices',exact:true})).toHaveAccessibleDescription('Action required on 1 device');
  expect(new Set(reads)).toEqual(new Set([pairedNode.id,otherNode.id]));
  await page.getByRole('region', { name: 'Security features' }).getByRole('link', { name: 'Manage device approvals and key fingerprints', exact: true }).click();

  await expect(page.getByRole('button', { name: 'Manage RKMS approvals for Archived device' })).toHaveCount(0);
  await expect(page.getByRole('article', { name: 'Device Light node' }).getByText('Approval pending', { exact: true })).toBeVisible();
  await expect(page.getByRole('article', { name: 'Device Kilo' }).getByText('Not registered', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Manage RKMS approvals for Light node' }).click();
  const panel = page.getByRole('region', { name: 'Workspace RKMS · Light node' });
  await expect(panel.getByRole('button', { name: 'Approve registration with passkey' })).toBeVisible();
  await expect(panel.getByText(keyId.slice(0, 12) + '…' + keyId.slice(-8))).toBeVisible();
  await panel.getByText('Registration fingerprints & epoch', { exact: true }).click();
  await expect(panel.getByText(keyId, { exact: true })).toBeVisible();
  await expect(panel.getByText('Data match: Not verified')).toBeVisible();
  expect(new Set(reads)).toEqual(new Set([pairedNode.id, otherNode.id]));
  expect(reads.at(-1)).toBe(pairedNode.id);

  await panel.getByRole('button', { name: 'Approve registration with passkey' }).click();
  await expect(panel.getByText('Registered keys · generation 1')).toBeVisible();
  await expect(panel.getByRole('button', { name: 'Approve unlock with passkey' })).toBeEnabled();
  await panel.getByRole('button', { name: 'Approve unlock with passkey' }).click();
  await expect(panel.getByText('No pending unlock requests.', { exact: false })).toBeVisible();
  await panel.getByRole('button', { name: 'Auto-approve for 24h' }).click();
  await expect(panel.getByText('Auto-approve trusted device', { exact: false })).toBeVisible();
  await panel.getByRole('button', { name: 'Require passkey' }).click();
  await expect(panel.getByText('Manual passkey', { exact: true })).toBeVisible();
  expect(commits.map(c => c.kind)).toEqual(['kms-register', 'kms-manual', 'kms-unlock', 'kms-unlock']);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
  await page.getByRole('button', { name: 'Manage RKMS approvals for Kilo' }).click();
  await expect(panel).toHaveCount(0);
  const second = page.getByRole('region', { name: 'Workspace RKMS · Kilo' });
  await expect(second.getByText('Not registered')).toBeVisible();
  expect(reads.at(-1)).toBe(otherNode.id);
  await expect(second.getByRole('button', { name: /Approve.*passkey/ })).toHaveCount(0);
});

test('read-only device panels do not offer approvals; disabled deployments do not poll KMS', async ({ page }) => {
  const reads: string[] = [];
  await registry(page, 'readonly');
  await page.route('**/v1/owner/policy/kms-registration?*', route => {
    reads.push(route.request().url());
    return route.fulfill({ json: new URL(route.request().url()).searchParams.get('node') === pairedNode.id ? {
      candidate: { proposal: candidateProposal, expiresAt: Date.now() + 300_000 }, registration: null,
    } : { candidate: null, registration: null }});
  });
  await page.goto('/#devices');
  await page.getByRole('button', { name: 'Manage RKMS approvals for Light node' }).click();
  const panel = page.getByRole('region', { name: 'Workspace RKMS · Light node' });
  await expect(panel.getByText('Registration pending', { exact: true }).first()).toBeVisible();
  await expect(panel.getByRole('button', { name: /Approve|Require passkey|Deny/ })).toHaveCount(0);
  await registry(page, 'manage', false);
  await page.reload();
  const readCount = reads.length;
  await expect(page.getByRole('heading', { name: 'Light node' })).toBeVisible();
  await expect(page.getByRole('button', { name: /Manage RKMS approvals/ })).toHaveCount(0);
  expect(reads).toHaveLength(readCount);
});
