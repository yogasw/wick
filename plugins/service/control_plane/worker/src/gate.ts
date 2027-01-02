// Gate Worker entry: owner dashboard + device/machine ingress + Registry DO.
// The built dashboard is inlined at bundle time (tools/gate-dashboard.ts, no
// Workers assets binding). The owner ingress allowlists those assets plus the
// registry routes; machine ingress handles the device origin.
import dashboard from "wick:gate-dashboard";
import {makeOwnerIngress as ownerIngress} from "./owner-ingress.ts";
import {withMachineIngress} from "./machine-ingress.ts";

export function makeOwnerIngress(authorize?:Parameters<typeof ownerIngress>[2],downstream?:Parameters<typeof ownerIngress>[3]){
  return ownerIngress(dashboard.assets,dashboard.revision,authorize,downstream);
}

export default withMachineIngress(makeOwnerIngress());
export {Registry} from "./index.ts";
export {RegistrySyncIdentity,RegistryChunkIdentity,RegistryJoinIdentity} from "./sync-identity.ts";
