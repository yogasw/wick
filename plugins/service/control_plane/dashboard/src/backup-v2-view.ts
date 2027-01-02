// Backup v2 owner view: validates GET /v1/backup-v2/status (Gate) and derives
// the card fields. Object keys are shown only as their file name; no URLs.
export interface BackupV2Table {name:string;rows:number;bytes:number;included:boolean;reason?:string}
export interface BackupV2DeviceView {
  device:string;key:string;file:string;sha256:string;size:number;verifiedAt:number;verified:boolean;
  plainSize:number|null;tables:BackupV2Table[];nextRunAt:number|null;restoreTest:string|null;raw:unknown
}
export interface TwoWayDeviceView {device:string;head:string;commits:number;lastCommitAt:number|null;usage:{day:string;up:number;down:number}[]}
export interface BackupV2RequestView {device:string;id:string;intent:'backup_v2_run'|'backup_v2_status';requestedAt:number;deliveredAt:number|null;completedAt:number|null}
export interface BackupV2ReportView {device:string;requestId:string|null;intent:string|null;state:string;reason:string|null;detail:string|null;verified:boolean;size:number|null;lastSuccessAt:number|null;lastCheckAt:number|null;reportedAt:number}
export interface BackupV2StatusView {configured:boolean;missing:string[];reason:string|null;devices:BackupV2DeviceView[];twoWay:TwoWayDeviceView[];requests:BackupV2RequestView[];reports:BackupV2ReportView[]}

const int=(v:unknown,min=0)=>typeof v==='number'&&Number.isSafeInteger(v)&&v>=min;

export function parseBackupV2Status(body:unknown):BackupV2StatusView|null{
  if(!body||typeof body!=='object'||Array.isArray(body))return null;
  const b=body as Record<string,unknown>;
  if(typeof b.configured!=='boolean'||!Array.isArray(b.devices))return null;
  const missing=Array.isArray(b.missing)?b.missing.filter((m):m is string=>typeof m==='string'):[];
  const devices:BackupV2DeviceView[]=[];
  for(const d of b.devices){
    const r=d as Record<string,any>, l=r?.latest;
    if(typeof r?.device!=='string'||!l||typeof l.key!=='string'||!/^[a-f0-9]{64}$/.test(l.sha256)||!int(l.size,1)||!int(l.verifiedAt,1))return null;
    const s=r.summary&&typeof r.summary==='object'?r.summary:null;
    const tables:BackupV2Table[]=Array.isArray(s?.tables)?s.tables.filter((t:any)=>typeof t?.name==='string').map((t:any)=>({
      name:t.name,rows:int(t.rows,-1)?t.rows:-1,bytes:int(t.bytes,-1)?t.bytes:-1,included:t.included===true,...(typeof t.reason==='string'?{reason:t.reason}:{})})):[];
    devices.push({device:r.device,key:l.key,file:l.key.split('/').pop()!,sha256:l.sha256,size:l.size,verifiedAt:l.verifiedAt,verified:l.verified===true,
      plainSize:int(s?.plainSize)?s.plainSize:null,tables,nextRunAt:int(s?.nextRunAt,1)?s.nextRunAt:null,
      restoreTest:typeof s?.restoreTest==='string'?s.restoreTest:null,raw:d});
  }
  const twoWay:TwoWayDeviceView[]=Array.isArray(b.twoWay)?b.twoWay.flatMap((d:any)=>typeof d?.device==='string'?[{device:d.device,head:typeof d.head==='string'?d.head:'',
    commits:int(d.commits)?d.commits:0,lastCommitAt:int(d.lastCommitAt,1)?d.lastCommitAt:null,
    usage:Array.isArray(d.usage)?d.usage.filter((u:any)=>typeof u?.day==='string'&&int(u.up)&&int(u.down)):[]}]:[]):[];
  // Owner requests / node reports: tolerant, a malformed row is skipped.
  const str=(v:unknown)=>typeof v==='string'?v:null, ms=(v:unknown)=>int(v,1)?v as number:null;
  const requests:BackupV2RequestView[]=Array.isArray(b.requests)?b.requests.flatMap((r:any)=>typeof r?.device==='string'&&typeof r.id==='string'&&
    (r.intent==='backup_v2_run'||r.intent==='backup_v2_status')&&int(r.requestedAt,1)?[{device:r.device,id:r.id,intent:r.intent,requestedAt:r.requestedAt,
      deliveredAt:ms(r.deliveredAt),completedAt:ms(r.completedAt)}]:[]):[];
  const reports:BackupV2ReportView[]=Array.isArray(b.reports)?b.reports.flatMap((r:any)=>typeof r?.device==='string'&&typeof r.state==='string'&&int(r.reportedAt,1)?[{
    device:r.device,requestId:str(r.requestId),intent:str(r.intent),state:r.state,reason:str(r.reason),detail:str(r.detail),verified:r.verified===true,
    size:int(r.size)?r.size:null,lastSuccessAt:ms(r.lastSuccessAt),lastCheckAt:ms(r.lastCheckAt),reportedAt:r.reportedAt}]:[]):[];
  return {configured:b.configured,missing,reason:typeof b.reason==='string'?b.reason:null,devices,twoWay,requests,reports};
}

export function formatBytes(n:number):string{
  if(n<0)return 'unknown';
  const units=['B','KB','MB','GB'];let i=0,v=n;
  while(v>=1024&&i<units.length-1){v/=1024;i++}
  return (i===0?String(v):v.toFixed(v<10?1:0))+' '+units[i];
}

export function tableTotals(tables:BackupV2Table[]){
  const sum=(xs:BackupV2Table[])=>xs.some(t=>t.bytes<0)?-1:xs.reduce((a,t)=>a+t.bytes,0);
  const inc=tables.filter(t=>t.included),exc=tables.filter(t=>!t.included);
  return {included:inc.length,excluded:exc.length,includedBytes:sum(inc),excludedBytes:sum(exc)};
}

export function restoreTestLabel(v:string|null):string{
  if(v==='local_ok')return 'Passed (node decrypted and opened the backup)';
  return v?v:'Not run';
}

/** Today's (last reported day) data usage of a device, up + down. */
export function latestUsage(d:TwoWayDeviceView){
  const u=d.usage.at(-1);
  return u?{day:u.day,up:u.up,down:u.down,total:u.up+u.down}:null;
}

/** Collapse the old DB delta / Rebaseline / Join / Data match cards: the node
 * reports legacy_sync_loop off, or (older node, no report) backup v2 is
 * verified for it and the old loop is not running. */
export function legacySyncCollapsed(runtime:{physicalDelta?:string;legacySync?:string}|null|undefined,backup:Pick<BackupV2DeviceView,'verified'>|null|undefined):boolean{
  if(runtime?.legacySync==='off')return true;
  if(runtime?.legacySync==='on')return false;
  return backup?.verified===true&&(!runtime||runtime.physicalDelta==='off');
}

/** Owner request line for a device: pending request, else the last node report. */
export function backupV2RequestLine(view:BackupV2StatusView|null,device:string,when:(ms:number)=>string):{pending:boolean;failed:boolean;text:string;detail:string|null}|null{
  const req=view?.requests.find(r=>r.device===device)??null, rep=view?.reports.find(r=>r.device===device)??null;
  if(req&&req.completedAt===null)return {pending:true,failed:false,detail:null,
    text:(req.intent==='backup_v2_run'?'Backup requested':'Status check requested')+(req.deliveredAt?' · device is working on it':' · waiting for the device to wake')};
  if(!rep)return null;
  const failed=rep.state==='failed'||rep.state==='unknown';
  const text=rep.verified&&rep.state==='verified'?`✓ Verified${rep.size!==null?' · '+formatBytes(rep.size):''}${rep.lastSuccessAt?' · '+when(rep.lastSuccessAt):''}`
    :`${rep.state}${rep.reason?' · '+rep.reason:''}`;
  return {pending:false,failed,text:text+' (reported '+when(rep.reportedAt)+')',detail:rep.detail};
}
