import { WorkerEntrypoint } from 'cloudflare:workers'
import { signPrivateCommand } from './command-signer.mjs'

export class PrivateCommandSigner extends WorkerEntrypoint {
  async sign(proposal, proof) {
    // Never send proof, signing-key details, or provider errors to the Registry.
    try {
      return await signPrivateCommand(proposal, proof, this.env)
    } catch {
      return null
    }
  }
}

export default {
  fetch() {
    return new Response(null, { status: 404 })
  },
}
