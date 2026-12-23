import { WorkerEntrypoint } from 'cloudflare:workers'
import { signPrivateCommand } from './command-signer.ts'
import type { SignerAnswer } from './command-signer.ts'
import type { WorkerEnv } from './types.ts'

export class PrivateCommandSigner extends WorkerEntrypoint<WorkerEnv> {
  async sign(proposal: unknown, proof: unknown): Promise<SignerAnswer> {
    // Never send proof, signing-key details, or provider errors to the Registry.
    try {
      return await signPrivateCommand(proposal, proof, this.env)
    } catch {
      return null
    }
  }
}

export default {
  fetch(): Response {
    return new Response(null, { status: 404 })
  },
}
