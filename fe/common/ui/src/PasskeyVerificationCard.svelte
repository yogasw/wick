<script lang="ts">
  // The WebAuthn ceremony and its browser lifecycle are shared with the legacy
  // sign-in and device approval scripts. The mount entry renders this card
  // before the existing controller binds its controls.
  type Props = {
    email: string;
    title: string;
    body: string;
    explicit?: boolean;
    approval?: boolean;
    backURL?: string;
  };
  let { email, title, body, explicit = false, approval = false, backURL = "" }: Props = $props();
</script>

  <div class="w-full max-w-sm rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 p-8 shadow-lg">
    <h1 class="text-xl font-semibold text-black-900 dark:text-white-100">{title}</h1>
    <p class="mt-2 text-sm text-black-800 dark:text-black-600">
      Signed in as {email}. {body}
    </p>
    <button type="button" id="passkey-verify" data-explicit={explicit ? "" : undefined} class="mt-5 w-full rounded-lg bg-green-500 px-4 py-3 text-sm font-medium text-white-100">Verify with passkey</button>
    <div id="passkey-progress" class="mt-3 hidden items-center gap-2 text-sm text-black-800 dark:text-black-600" aria-hidden="true">
      <span class="inline-block size-4 shrink-0 animate-spin rounded-full border-2 border-green-500 border-t-transparent"></span>
      <span>Verification in progress</span>
    </div>
    <p id="passkey-status" role="status" aria-live="polite" class="mt-2 text-sm text-black-800 dark:text-black-600"></p>
    <div class="mt-3 flex flex-wrap gap-2">
      <button type="button" id="passkey-cancel" disabled class="flex-1 rounded-lg border border-white-400 dark:border-navy-600 px-4 py-2 text-sm font-medium text-black-900 dark:text-white-100 disabled:opacity-50">Cancel</button>
      <button type="button" id="passkey-recheck" class="flex-1 rounded-lg border border-white-400 dark:border-navy-600 px-4 py-2 text-sm font-medium text-black-900 dark:text-white-100 disabled:opacity-50">Recheck access</button>
    </div>
    {#if backURL}
      <a href={backURL} class="mt-3 block text-center text-sm text-black-800 dark:text-black-600 hover:text-green-500">Back to dashboard</a>
    {/if}
    {#if approval}
      <div class="mt-4 border-t border-white-300 dark:border-navy-600 pt-4">
        <p class="text-sm text-black-800 dark:text-black-600">Passkey on another device?</p>
        <button type="button" id="approval-start" class="mt-2 w-full rounded-lg border border-white-400 dark:border-navy-600 px-4 py-2 text-sm font-medium text-black-900 dark:text-white-100">Approve from a signed-in device</button>
        <div id="approval-box" class="mt-3 hidden text-center">
          <p class="text-sm text-black-800 dark:text-black-600">On a device where you are signed in, open Profile › Devices and pick this number:</p>
          <p id="approval-code" class="mt-2 text-5xl font-bold tracking-wider text-black-900 dark:text-white-100"></p>
          <p id="approval-status" role="status" class="mt-2 text-sm text-black-800 dark:text-black-600"></p>
        </div>
      </div>
    {/if}
    <form method="POST" action="/auth/logout" class="mt-4">
      <button type="submit" class="w-full rounded-lg border border-white-400 dark:border-navy-600 px-4 py-2 text-sm font-medium text-black-900 dark:text-white-100">Sign out</button>
    </form>
  </div>
