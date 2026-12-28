import { flushSync, mount } from "svelte";
import PasskeyVerificationCard from "./PasskeyVerificationCard.svelte";

const target = document.getElementById("passkey-verification-root");
if (target) {
  const { email = "", title = "", body = "", backUrl = "", requireClick, approval } = target.dataset;
  // The next classic script binds passkey and device approval controls.
  // Ensure the shared card exists before that script executes.
  flushSync(() => mount(PasskeyVerificationCard, {
    target,
    props: { email, title, body, backURL: backUrl, explicit: requireClick === "true", approval: approval === "true" },
  }));
}
