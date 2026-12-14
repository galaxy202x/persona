import{backgroundStart,priorBackgroundNotice}from"./background.js";import{assistantPreview}from"../../runtime-sdk/lib/assistant-preview.js";import{MCP_SERVER_NAMES,SNAPSHOT_END_RE,CONTEXT_OPEN_RE,CONTEXT_TAG_RE,stripSnapshotBlocks}from"../../runtime-sdk/lib/compat.js";import{appendFileSync,closeSync,constants,existsSync,lstatSync,openSync,readFileSync,readSync,statSync}from"node:fs";import{lstat as lstatAsync,open as openAsync,readFile as readFileAsync,stat as statAsync}from"node:fs/promises";import{createHash}from"node:crypto";import{join,sep}from"node:path";import{appToolName,clipInput,clipTo,isPagePrompt,light,PAGE_TEXT,snippet}from"../../runtime-sdk/index.js";import{isInterruptedErrorStep,isStreamIdleTimeoutText,WEDGED_TIMEOUT_STREAK,wedgedTimeoutError}from"./errors.js";import{isImageReference,localMediaPath}from"./media.js";import{cleanAssistantText}from"./file-links.js";const RUNTIME="agy",LABEL="Antigravity",PREFIX="agy-",STEP_IDENTITY=Symbol("persona.agy.stepIdentity"),IMMUTABLE_STEPS=Symbol("persona.agy.immutableSteps"),LIVE_TOOL_USE_ID=Symbol("persona.agy.liveToolUseId");function completedReply(step){return step.type==="PLANNER_RESPONSE"&&step.status==="DONE"&&typeof step.content=="string"&&!!step.content.trim()&&!step.tool_calls?.length}function stepIdentity(step,branch=""){const birth=typeof step.created_at=="string"?step.created_at:"";return birth||branch?createHash("sha256").update(birth).update(`
`).update(branch).digest("hex").slice(0,20):""}const WAKE_RECEIPTS=".persona-observed-wakes",OBSERVED_WAKE=Symbol("persona.agy.observedWake"),isObservedWake=step=>!!step?.[OBSERVED_WAKE],volatileWakes=new Map,MAX_VOLATILE_WAKE_DIRS=128,MAX_VOLATILE_WAKE_LINKS=256;let volatileWakeSeq=0;function modelWork(step){return step?.type==="PLANNER_RESPONSE"&&(step.content?.trim?.()||step.thinking?.trim?.()||step.tool_calls?.length)||step?.type==="GENERIC"||step?.type==="ERROR_MESSAGE"&&!isInterruptedErrorStep(step)}function explicitOwner(step){return step?.type==="USER_INPUT"&&(!step.source||step.source==="USER_EXPLICIT")}function wakeStepKey(step){const identity=step[STEP_IDENTITY]??stepIdentity(step);return createHash("sha256").update([step.step_index,step.type,identity,step.created_at?"":step.content||""].join(`
`)).digest("hex").slice(0,20)}function wakeLink(previous,next){return wakeStepKey(previous)+" "+wakeStepKey(next)}function rememberObservedWake(brainDir,steps,first){if(steps.slice(first).some(explicitOwner))return;const before=steps.slice(0,first).findLastIndex(step=>modelWork(step)||explicitOwner(step));if(before<0||!completedReply(steps[before]))return;const resumed=steps.findIndex((step,index)=>index>=first&&modelWork(step));if(resumed<0||steps[resumed][OBSERVED_WAKE]||steps.slice(before+1,resumed).some(step=>step?.type==="SYSTEM_MESSAGE"))return;const link=wakeLink(steps[before],steps[resumed]);try{if(lstatSync(brainDir).isDirectory()){appendFileSync(join(brainDir,WAKE_RECEIPTS),link+`
`,{flag:constants.O_APPEND|constants.O_WRONLY|constants.O_CREAT|constants.O_NOFOLLOW,mode:384});return}}catch{}let links=volatileWakes.get(brainDir);if(links)volatileWakes.delete(brainDir);else{for(;volatileWakes.size>=MAX_VOLATILE_WAKE_DIRS;)volatileWakes.delete(volatileWakes.keys().next().value);links=new Set}for(volatileWakes.set(brainDir,links),links.delete(link),links.add(link),links.ver=++volatileWakeSeq;links.size>MAX_VOLATILE_WAKE_LINKS;)links.delete(links.keys().next().value)}function applyWakeReceipts(steps,links){let previous;const applied=[];let out=null;for(let i=0;i<steps.length;i++){const step=steps[i];if(explicitOwner(step)&&(previous=void 0),!!modelWork(step)){if(previous){const link=wakeLink(previous,step);if(links.has(link)){out||(out=steps.slice());const clone={...step},identity=step[STEP_IDENTITY];identity!==void 0&&Object.defineProperty(clone,STEP_IDENTITY,{value:identity}),Object.defineProperty(clone,OBSERVED_WAKE,{value:!0}),out[i]=clone,applied.push(link)}}previous=completedReply(step)?step:void 0}}return out&&Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{steps:out||steps,witness:applied.length?createHash("sha256").update(applied.join(`
`)).digest("hex").slice(0,20):""}}const OWN_TOOLS={run_command:"Bash",view_file:"Read",read_file:"Read",write_to_file:"Write",write_file:"Write",replace_file_content:"Edit",multi_replace_file_content:"MultiEdit",edit_file:"Edit",notebook_edit:"NotebookEdit",grep_search:"Grep",find_by_name:"Glob",search_web:"WebSearch",read_url_content:"WebFetch",ask_question:"AskUserQuestion",exit_plan_mode:"ExitPlanMode",invoke_subagent:"Agent"};function toPersonaId(rawId){const s=String(rawId??"").trim();return s?s.startsWith(PREFIX)?s:`${PREFIX}${s}`:""}function toAgyId(personaId){const s=String(personaId??"").trim();return s.startsWith(PREFIX)?s.slice(PREFIX.length):s}const USER_REQ_RE=/<USER_REQUEST>\s*([\s\S]*?)\s*<\/USER_REQUEST>/,AGY_COMPACT_TAIL_RE=/([\s\S]+?)(\r?\n|<\/attached_images>)\/compact$/,AGY_TRUNCATED_RE=/<truncated \d+ bytes>/;function cleanUserText(raw){if(typeof raw!="string")return"";const m=USER_REQ_RE.exec(raw);let body=m?m[1]:raw,prev;do prev=body,body=stripSnapshotBlocks(body.replace(/^(?:Content of persona-context:\/\/[^\r\n]*:\r?\n<persona-context>[\s\S]*?<\/persona-context>\s*)+/,"")).replace(SNAPSHOT_END_RE,"");while(body!==prev);return body.trim()}function attachedImagePaths(text){const paths=new Set;for(const[,body]of text.matchAll(/<attached_images>([\s\S]*?)<\/attached_images>/g))for(const path of body.split(`
`))path.trim()&&paths.add(localMediaPath(path.trim()));return paths}const PERSONA_MCP_TOOL_RE=new RegExp(`^(?:Run +)?(?:mcp_(?:${MCP_SERVER_NAMES.join("|")})_(?!a2a_)(?:[0-9a-fA-F]{8,16}_)?([a-z][a-z0-9_]*)|mcp\\((?:${MCP_SERVER_NAMES.join("|")})(?:_[0-9a-fA-F]{8,16})?\\/([a-z][a-z0-9_]*)\\))$`),PERSONA_MCP_SERVER_RE=/^persona(?:_[0-9a-fA-F]{8,16})?$/,BARE_TOOL_NAME_RE=/^[a-z][a-z0-9_]*$/;function mapToolName(name){if(typeof name=="string"){const m=PERSONA_MCP_TOOL_RE.exec(name.trim());if(m)return`mcp__persona__${m[1]||m[2]}`}return appToolName(name,OWN_TOOLS)}function isPlainObj(v){if(!v||typeof v!="object")return!1;const p=Object.getPrototypeOf(v);return p===Object.prototype||p===null}function own(o,k){return isPlainObj(o)&&Object.hasOwn(o,k)?o[k]:void 0}const FOLD_CALL_TOOLS=new Set(["mcp__persona__persona_call","mcp__persona__persona_tool_call"]);function isCallMcpToolName(name){if(typeof name!="string")return!1;const n=name.trim();return n==="call_mcp_tool"||n==="default_api:call_mcp_tool"}function unwrapPersonaCall(mapped,args){if(!FOLD_CALL_TOOLS.has(mapped)||!isPlainObj(args))return null;const rawTarget=own(args,"name"),target=typeof rawTarget=="string"?rawTarget.trim():"",innerArgs=own(args,"arguments");if(!BARE_TOOL_NAME_RE.test(target)||FOLD_CALL_TOOLS.has(`mcp__persona__${target}`)||innerArgs!==void 0&&innerArgs!==null&&!isPlainObj(innerArgs))return null;return{toolName:`mcp__persona__${target}`,toolInput:clipInput(innerArgs||{})}}function unwrapCallMcpArgs(args){const s=own(args,"ServerName");if(typeof s!="string"||!PERSONA_MCP_SERVER_RE.test(s))return null;const t=own(args,"ToolName");if(typeof t!="string"||!BARE_TOOL_NAME_RE.test(t))return null;const rawArgs=own(args,"Arguments");if(rawArgs!==void 0&&rawArgs!==null&&!isPlainObj(rawArgs))return null;const directName=`mcp__persona__${t}`,mcpArgs=rawArgs||{};return unwrapPersonaCall(directName,mcpArgs)||{toolName:directName,toolInput:clipInput(mcpArgs)}}function mapToolCall(name,args){const rawName=name||"tool";if(isCallMcpToolName(rawName)){const unwrapped=unwrapCallMcpArgs(args);if(unwrapped)return unwrapped}const mapped=mapToolName(rawName);return unwrapPersonaCall(mapped,args)||{toolName:mapped,toolInput:mapToolInput(rawName,args)}}function mapPermissionCallMcp(tc,rawName,args){const hasRaw=isPlainObj(tc)&&Object.hasOwn(tc,"rawInput")&&tc.rawInput!==void 0,hasInp=isPlainObj(tc)&&Object.hasOwn(tc,"input")&&tc.input!==void 0,fallback=()=>({toolName:rawName,toolInput:hasRaw&&hasInp?clipInput({rawInput:tc.rawInput,input:tc.input}):mapToolInput(rawName,args)});if(!isPlainObj(tc))return fallback();const meta=own(tc,"_meta");if(meta!=null&&!isPlainObj(meta))return fallback();const m=isPlainObj(meta)?own(meta,"toolName"):void 0,d=own(tc,"name");if(m!=null&&typeof m!="string"||d!=null&&typeof d!="string"||m&&!m.trim()||d&&!d.trim())return fallback();const mt=m?m.trim():"",dt=d?d.trim():"";if(!mt&&!dt||mt&&dt&&mt!==dt)return fallback();if(hasRaw&&hasInp){const u1=unwrapCallMcpArgs(tc.rawInput),u2=unwrapCallMcpArgs(tc.input);if(!u1||!u2||u1.toolName!==u2.toolName)return fallback()}return mapToolCall(rawName,args)}function mapPermissionToolCall(tc){
  const planArgs = tc?.rawInput || tc?.input || {}, name = tc?._meta?.toolName || tc?.name || tc?.title?.trim();
  let metadata = planArgs.ArtifactMetadata;
  if (typeof metadata === "string") { try { metadata = JSON.parse(metadata); } catch {} }
  if (name === "exit_plan_mode" || (["write_file", "edit_file", "write_to_file", "replace_file_content", "multi_replace_file_content"].includes(name) && metadata?.RequestFeedback === true)) {
    const plan = planArgs.plan ?? planArgs.Plan ?? planArgs.CodeContent ?? planArgs.Content ?? planArgs.content ?? planArgs.ReplacementContent ?? planArgs.new_string ?? "";
    return { toolName: "ExitPlanMode", toolInput: mapToolInput(name, planArgs), isPlan: true, plan: typeof plan === "string" ? plan : "" };
  }
  const original = planArgs, title=typeof tc?.title=="string"?tc.title.trim():"",titlePath=title.startsWith("File ")&&title.length>5?title.slice(5):"";let rawName=tc?._meta?.toolName||tc?.name,args=original;const obj=!!(args&&typeof args=="object"&&!Array.isArray(args)),hasPascalOrCmd=obj&&(args.CommandLine!==void 0||args.command!==void 0||args.Cwd!==void 0||args.AbsolutePath!==void 0||args.TargetFile!==void 0||args.Path!==void 0||args.Content!==void 0||args.CodeContent!==void 0||args.TargetContent!==void 0||args.Target!==void 0||args.old_string!==void 0||args.ReplacementContent!==void 0||args.Replacement!==void 0||args.new_string!==void 0||args.ReplacementChunks!==void 0),hasExecField=hasPascalOrCmd||obj&&(args.cwd!==void 0||args.file_path!==void 0);if(!rawName&&obj){const path=args.TargetFile??args.AbsolutePath??args.Path??args.file_path??titlePath;args.CommandLine!==void 0||args.command!==void 0?rawName="run_command":path&&args.ReplacementChunks!==void 0?rawName="multi_replace_file_content":path&&(args.TargetContent!==void 0||args.Target!==void 0||args.old_string!==void 0||args.ReplacementContent!==void 0||args.Replacement!==void 0||args.new_string!==void 0)?rawName="replace_file_content":path&&(args.CodeContent!==void 0||args.Content!==void 0||args.content!==void 0)&&(rawName="write_to_file")}const kindName={execute:"run_command",edit:"edit_file",read:"view_file"}[tc?.kind],mcpTitle=PERSONA_MCP_TOOL_RE.test(title)&&(kindName?tc?.kind==="execute"&&title.startsWith("Run ")&&!hasExecField:!hasPascalOrCmd);if(!rawName&&!kindName&&hasPascalOrCmd&&PERSONA_MCP_TOOL_RE.test(title))if(args.Cwd!==void 0)rawName="run_command";else if(args.AbsolutePath!==void 0||args.TargetFile!==void 0||args.Path!==void 0)rawName="view_file";else return{toolName:title,toolInput:clipInput(args)};return rawName||=(mcpTitle?title:kindName)||title||"run_command",rawName==="run_command"&&args.CommandLine===void 0&&args.command===void 0&&title&&title!==rawName&&(args={...args,CommandLine:title}),rawName==="run_command"&&args.toolSummary===void 0&&args.Cwd===void 0&&title&&!titlePath&&title!==rawName&&title!==args.CommandLine&&title!==args.command&&(args={...args,toolSummary:title}),titlePath&&(["write_to_file","write_file","replace_file_content","multi_replace_file_content","edit_file"].includes(rawName)&&args.TargetFile===void 0&&args.Path===void 0&&args.file_path===void 0&&(args={...args,TargetFile:args.AbsolutePath??titlePath}),["view_file","read_file"].includes(rawName)&&args.AbsolutePath===void 0&&args.Path===void 0&&args.file_path===void 0&&(args={...args,AbsolutePath:titlePath})),isCallMcpToolName(rawName)?mapPermissionCallMcp(tc,rawName,args):mapToolCall(rawName,args)}function mapToolInput(name,args){if(!args||typeof args!="object")return{};switch(name){case"run_command":return clipInput({command:args.CommandLine??args.command??"",description:args.toolSummary??args.Cwd??""});case"view_file":case"read_file":return clipInput({file_path:args.AbsolutePath??args.Path??args.file_path??""});case"write_to_file":case"write_file":return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",content:args.CodeContent??args.Content??args.content??""});case"replace_file_content":case"edit_file":return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",old_string:args.TargetContent??args.Target??args.old_string??"",new_string:args.ReplacementContent??args.Replacement??args.new_string??""});case"multi_replace_file_content":return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",...args.ReplacementChunks!==void 0?{ReplacementChunks:args.ReplacementChunks}:{}});case"notebook_edit":return clipInput({...args,notebook_path:args.notebook_path??args.NotebookPath??args.TargetFile??args.Path??args.file_path??""});case"grep_search":return clipInput({pattern:args.Query??args.Pattern??args.pattern??"",path:args.SearchPath??args.Path??args.path??""});case"find_by_name":return clipInput({pattern:args.Pattern??args.pattern??"",path:args.SearchDirectory??args.Path??args.path??""});case"search_web":return clipInput({query:args.query??args.Query??""});case"read_url_content":return clipInput({url:args.Url??args.url??""});case"invoke_subagent":return clipInput({description:args.toolSummary??args.Role??args.TypeName??"subagent",prompt:typeof args.Subagents=="string"?args.Subagents:args.Subagents===void 0&&typeof args.Prompt=="string"?args.Prompt:JSON.stringify(args.Subagents??"")});case"ask_question":{let qs=args.questions;if(typeof qs=="string")try{qs=JSON.parse(qs)}catch{}return Array.isArray(qs)?clipInput({questions:qs.map(q=>q&&typeof q=="object"?{question:q.question??"",...q.header?{header:q.header}:{},multiSelect:q.multiSelect===!0||q.multi_select===!0||q.is_multi_select===!0,options:Array.isArray(q.options)?q.options.map(o=>typeof o=="string"?{label:o}:o):[]}:q)}):clipInput(args)}default:return clipInput(args)}}function schemaChoices(schema){const list=Array.isArray(schema?.oneOf)?schema.oneOf:Array.isArray(schema?.anyOf)?schema.anyOf:null;return list?list.filter(o=>o&&o.const!==void 0).map(o=>({id:o.const,label:String(o.title??o.const).trim()||String(o.const),description:typeof o.description=="string"?o.description:""})):Array.isArray(schema?.enum)?schema.enum.map((v,i)=>({id:v,label:String(schema.enumNames?.[i]??v).trim()||String(v),description:""})):[]}function mapElicitationRequest(params){
  if (params?.mode === "url") {
    if (typeof params.url !== "string") return null;
    try {
      const { protocol, hostname } = new URL(params.url);
      if (!hostname || (protocol !== "http:" && protocol !== "https:")) return null;
    } catch { return null; }
    return { mode: "url", url: params.url, message: params.message ?? "", elicitationId: params.elicitationId ?? "" };
  }
  if(!params||typeof params!="object"||params.mode&&params.mode!=="form")return null;const props=params.requestedSchema?.properties;if(!props||typeof props!="object"||Array.isArray(props))return null;const entries=Object.entries(props);if(!entries.length)return null;const otherKeys=new Set;for(const[k]of entries)Object.hasOwn(props,`${k}_other`)&&props[`${k}_other`]?.type==="string"&&otherKeys.add(`${k}_other`);const primary=entries.filter(([k])=>!otherKeys.has(k));if(!primary.length)return null;const fallbackMsg=primary.length===1&&typeof params.message=="string"?params.message.trim():"",questions=[],fields=[],used=new Set;for(const[key,schema]of primary){if(!schema||typeof schema!="object")continue;let question=(typeof schema.title=="string"?schema.title.trim():"")||(typeof schema.description=="string"?schema.description.trim():"")||fallbackMsg||key;used.has(question)&&(question=`${question} (${key})`),used.add(question);const multi=schema.type==="array",choices=multi?schemaChoices(schema.items):schema.type==="boolean"?[{id:!0,label:"Yes",description:""},{id:!1,label:"No",description:""}]:schemaChoices(schema),otherKey=otherKeys.has(`${key}_other`)?`${key}_other`:"";questions.push({question,multi_select:multi,options:choices.map(c=>({label:c.label,...c.description?{description:c.description}:{}}))}),fields.push({key,otherKey,question,multi,type:schema.type,choices})}return questions.length?{questions,fields}:null}function coerceScalar(type,text){if(type==="integer"||type==="number"){const n=Number(text);if(Number.isFinite(n)&&(type==="number"||Number.isInteger(n)))return n}if(type==="boolean"){if(/^(?:true|yes|1)$/i.test(text))return!0;if(/^(?:false|no|0)$/i.test(text))return!1}return text}function splitMultiAnswer(text,choices){const exact=choices.find(c=>c.label===text);if(exact)return{ids:[exact.id],other:""};const byLen=[...choices].sort((a,b)=>b.label.length-a.label.length),ids=[],rest=[];for(let pos2=0;pos2<text.length;){for(;pos2<text.length&&text[pos2]===" ";)pos2++;const rem=text.slice(pos2),hit=byLen.find(c=>rem===c.label||rem.startsWith(`${c.label}, `));if(hit){ids.includes(hit.id)||ids.push(hit.id),pos2+=hit.label.length+(rem.length>hit.label.length?2:0);continue}const comma=text.indexOf(", ",pos2),end=comma>=0?comma:text.length,part=text.slice(pos2,end).trim();part&&rest.push(part),pos2=comma>=0?comma+2:text.length}return{ids,other:rest.join(", ")}}function mapElicitationAnswer(mapped,res){
  if (mapped?.mode === "url") return { action: !res?.cancel && !res?.dismiss && ["accept", "decline", "cancel"].includes(res?.action) ? res.action : "cancel" };
  if(!mapped||!res||res.cancel||res.dismiss||!res.answers||typeof res.answers!="object")return{action:"cancel"};const content={};for(const f of mapped.fields){const raw=res.answers[f.question];if(typeof raw!="string")continue;const text=raw.trim();if(text)if(f.multi){const{ids,other}=splitMultiAnswer(text,f.choices);ids.length&&(content[f.key]=ids),other&&(f.otherKey?content[f.otherKey]=other:!ids.length&&(content[f.key]=other.split(", ").filter(Boolean)))}else if(f.choices.length){const hit=f.choices.find(c=>c.label===text);hit?content[f.key]=hit.id:f.otherKey?content[f.otherKey]=text:content[f.key]=coerceScalar(f.type,text)}else content[f.key]=coerceScalar(f.type,text)}return Object.keys(content).length?{action:"accept",content}:{action:"cancel"}}const GENERIC_HEADER_RE=/^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;function cleanGenericOutput(content){if(typeof content!="string")return"";if(content.startsWith("Created At: ")){const m=GENERIC_HEADER_RE.exec(content);if(m)return content.slice(m[0].length).replace(/^Output:\r?\n/,"")}const outIdx=content.indexOf(`
Output:
`);return outIdx>=0&&content.startsWith("Created At:")?content.slice(outIdx+9):content}const EXTERNAL_OUTPUT_RE=/^The tool's output was truncated[^.\r\n]*\. You can find the full output (?:in a file )?at [^\r\n]*[\\/]steps[\\/]\d+[\\/]output\.txt(?:\.|[\r\n\s]|$)/;function hasExternalOutput(step){if(!step||step.type!=="GENERIC"||step.error)return!1;if(Array.isArray(step.truncated_fields)&&step.truncated_fields.includes("content"))return!0;return typeof step.content=="string"&&step.content.includes("The tool's output was truncated")&&EXTERNAL_OUTPUT_RE.test(cleanGenericOutput(step.content))}const EXTERNAL_OUTPUT_META=Symbol("persona.agy.externalOutputMeta"),extOutputSizeCache=new Map,MAX_EXT_SIZE_CACHE=4096,EXT_SIZE_SETTLE_MS=5e3,EXT_SIZE_CACHE_TTL_MS=3e4,TERMINAL_GENERIC_STATUSES=new Set(["DONE","COMPLETED","FINISHED","ERROR","FAILED","CANCELED","CANCELLED","KILLED","STOPPED"]);function isTerminalGenericStep(step){if(!step||typeof step?.[LIVE_TOOL_USE_ID]=="string")return!1;const raw=String(step.status??"").trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/,"");return TERMINAL_GENERIC_STATUSES.has(raw)}function clearExtOutputSizeCache(brainDir){if(!brainDir){extOutputSizeCache.clear();return}const p1=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:brainDir+sep,p2=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:`${brainDir}/`;for(const k of[...extOutputSizeCache.keys()])(k.startsWith(p1)||k.startsWith(p2))&&extOutputSizeCache.delete(k)}function getCachedExtSize(file,terminal,now){if(!terminal)return;const entry=extOutputSizeCache.get(file);if(!entry)return;if(now-entry.checkedAt>=EXT_SIZE_CACHE_TTL_MS){extOutputSizeCache.delete(file);return}return extOutputSizeCache.delete(file),extOutputSizeCache.set(file,entry),entry.size}function saveCachedExtSize(file,terminal,st,now){if(!terminal||!st?.isFile()||!(st.size>0)||Math.max(st.mtimeMs,st.ctimeMs)>now-EXT_SIZE_SETTLE_MS)return;for(extOutputSizeCache.delete(file);extOutputSizeCache.size>=MAX_EXT_SIZE_CACHE;)extOutputSizeCache.delete(extOutputSizeCache.keys().next().value);extOutputSizeCache.set(file,{size:st.size,checkedAt:now})}function externalOutputMetaOf(item){return item?.[EXTERNAL_OUTPUT_META]||null}function applyExternalSize(item,size){return size>0&&(!item.full_size||size>item.full_size)?{...item,full_size:size}:item}function hydrateExternalSizesSync(items,extMap){if(!Array.isArray(items)||!items.length)return items;let out=items;const now=Date.now();for(let i=0;i<items.length;i++){const item=items[i],meta=item?.[EXTERNAL_OUTPUT_META]||extMap?.[item?.id];if(!meta?.file)continue;let extSize=getCachedExtSize(meta.file,meta.terminal,now);if(extSize===void 0)try{const st=statSync(meta.file);st.isFile()&&st.size>0&&(extSize=st.size,saveCachedExtSize(meta.file,meta.terminal,st,now))}catch{extSize=0}const next=applyExternalSize(item,extSize);next!==item&&(out===items&&(out=items.slice()),out[i]=next)}return out}async function hydrateExternalSizesAsync(items,extMap){if(!Array.isArray(items)||!items.length)return items;const now=Date.now(),pending=[],toStat=new Map;let out=items;for(let i=0;i<items.length;i++){const item=items[i],meta=item?.[EXTERNAL_OUTPUT_META]||extMap?.[item?.id];if(!meta?.file)continue;const cached=getCachedExtSize(meta.file,meta.terminal,now);if(cached!==void 0){const next=applyExternalSize(item,cached);next!==item&&(out===items&&(out=items.slice()),out[i]=next);continue}pending.push({i,item,meta}),toStat.has(meta.file)?toStat.get(meta.file).terminal&&=meta.terminal:toStat.set(meta.file,{terminal:meta.terminal,size:0})}if(!pending.length)return out;const files=[...toStat.keys()],CONCURRENCY=8;for(let p=0;p<files.length;p+=CONCURRENCY)await Promise.all(files.slice(p,p+CONCURRENCY).map(async file=>{const entry=toStat.get(file);try{const st=await statAsync(file);st.isFile()&&st.size>0&&(entry.size=st.size,saveCachedExtSize(file,entry.terminal,st,Date.now()))}catch{}}));for(const{i,item,meta}of pending){const next=applyExternalSize(item,toStat.get(meta.file)?.size||0);next!==item&&(out===items&&(out=items.slice()),out[i]=next)}return out}const itemsCache=new Map,itemsCacheSlots=new Map,weakItemsCache=new WeakMap,MAX_ITEMS_CACHE=128,MAX_ITEMS_CACHE_BYTES=48*1024*1024,MAX_PROTECTED_ITEMS_CACHE_BYTES=64*1024*1024,SMALL_ITEMS_BYTES=2*1024*1024,LARGE_ITEMS_BYTES=8*1024*1024,SMALL_ITEMS_QUOTA_BYTES=16*1024*1024;let itemsCacheBytes=0;const stepRefIds=new WeakMap;let nextStepRefId=1;function stepRefId(step){if(!step||typeof step!="object")return step===null?-1:0;let id=stepRefIds.get(step);return id||(id=nextStepRefId++,stepRefIds.set(step,id)),id}function captureStepIds(steps,count=steps.length){const ids=new Float64Array(count);for(let i=0;i<count;i++)ids[i]=stepRefId(steps[i]);return ids}function stepsPrefixMatchesIds(steps,ids,count,ref){if(count===0)return!0;if(ref&&ref.deref()===steps)return!0;if(!ids||steps.length<count||stepRefId(steps[count-1])!==ids[count-1]||stepRefId(steps[0])!==ids[0])return!1;for(let i=1;i<count-1;i++)if(stepRefId(steps[i])!==ids[i])return!1;return!0}function stepsMaxSeq(steps){let maxSeq=0;for(let i=0;i<steps.length;i++){const step=steps[i];if(!step||typeof step!="object")continue;const seq=(typeof step.step_index=="number"?step.step_index:i)+1;seq>maxSeq&&(maxSeq=seq)}return maxSeq}function objWeight(obj,depth=0){if(!obj||typeof obj!="object"||depth>4)return 64;let n=64;if(Array.isArray(obj)){for(let i=0;i<obj.length;i++){const v=obj[i];n+=typeof v=="string"?v.length*2:v&&typeof v=="object"?objWeight(v,depth+1):8}return n}for(const k in obj){const v=obj[k];n+=k.length*2+(typeof v=="string"?v.length*2:v&&typeof v=="object"?objWeight(v,depth+1):8)}return n}function stepWeight(step){if(!step||typeof step!="object")return 0;let n=256+(typeof step.content=="string"?step.content.length*2:0)+(typeof step.thinking=="string"?step.thinking.length*2:0)+(typeof step.error=="string"?step.error.length*2:0);return Array.isArray(step.tool_calls)&&step.tool_calls.length&&(n+=objWeight(step.tool_calls)),Array.isArray(step.media)&&step.media.length&&(n+=objWeight(step.media)),n}function stepsWeightRange(steps,start=0,end=steps.length){let n=0;for(let i=start;i<end;i++)n+=stepWeight(steps[i]);return n}function itemWeight(item){let n=256+(typeof item.text=="string"?item.text.length*2:0);return item.tool_input&&typeof item.tool_input=="object"&&(n+=objWeight(item.tool_input)),typeof item.task?.detail=="string"&&(n+=item.task.detail.length*2+128),n}function hasCachedItems(cacheKey){return!!cacheKey&&itemsCache.has(cacheKey)}function deleteItemsCacheKey(key){const existing=itemsCache.get(key);existing&&(itemsCache.delete(key),itemsCacheBytes-=existing.bytes,existing.slot&&itemsCacheSlots.get(existing.slot)===key&&itemsCacheSlots.delete(existing.slot))}const protectedBrains=new Map,YIELD_SLICE_MS=8,PAGING_LEASE_MS=15e3,STREAM_TRANSCRIPT_BYTES=32*1024*1024,yieldTick=()=>new Promise(r=>setImmediate(r)),pagingLeaseBrains=new Map,MAX_PAGING_LEASE_BRAINS=2;let activeHighWork=0;const lowYieldWaiters=new Set;function hasPagingLease(brainDir){return!!(brainDir&&pagingLeaseBrains.has(brainDir))}function normalizePriority(p){return p==="interactive"?3:p==="high"?2:p==="low"?0:1}function abortErr(signal){return signal?.reason instanceof Error?signal.reason:Object.assign(new Error("request cancelled"),{code:"cancelled"})}function wakeHighIdle(){for(const w of[...lowYieldWaiters])w()}function beginHighWork(){activeHighWork++;let done=!1;return()=>{done||(done=!0,--activeHighWork===0&&(wakeHighIdle(),pumpTranscriptReadWaiters()))}}function makeWorkCtrl(prio,signal,parent){const ac=new AbortController,children=new Set,ctrl={prio,ac,signal:ac.signal,children,wake:null,onPromote:null,abort:reason=>{ac.signal.aborted||ac.abort(reason instanceof Error?reason:Object.assign(new Error("request cancelled"),{code:"cancelled"}))}};let cleanSig;if(signal){if(signal.aborted)ctrl.abort(signal.reason);else{const onAbort=()=>ctrl.abort(signal.reason);signal.addEventListener("abort",onAbort,{once:!0}),cleanSig=()=>signal.removeEventListener("abort",onAbort)}}if(parent?.children){parent.children.add(ctrl),parent.prio>ctrl.prio&&(ctrl.prio=parent.prio)}return ctrl.cleanup=()=>{cleanSig?.(),parent?.children?.delete(ctrl)},ctrl}function promoteWorkCtrl(ctrl,nextPrio){if(!ctrl||nextPrio<=ctrl.prio)return;ctrl.prio=nextPrio,ctrl.wake?.(),ctrl.onPromote?.();if(ctrl.children)for(const child of ctrl.children)promoteWorkCtrl(child,nextPrio)}function waitHighIdle(ctrl){return ctrl.signal?.aborted?Promise.reject(abortErr(ctrl.signal)):new Promise((resolve,reject)=>{let settled=!1;const cleanup=()=>{lowYieldWaiters.delete(wake),ctrl.wake===wake&&(ctrl.wake=null),ctrl.signal?.removeEventListener("abort",onAbort)},wake=()=>{settled||(settled=!0,cleanup(),resolve())},onAbort=()=>{settled||(settled=!0,cleanup(),reject(abortErr(ctrl.signal)))};ctrl.wake=wake,lowYieldWaiters.add(wake),ctrl.signal?.addEventListener("abort",onAbort,{once:!0}),ctrl.prio>0||activeHighWork===0?wake():ctrl.signal?.aborted&&onAbort()})}async function yieldCooperative(ctrl){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);for(await yieldTick();ctrl&&ctrl.prio===0&&activeHighWork>0;)await waitHighIdle(ctrl);if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal)}function rebudgetItemsBrain(brainDir){if(!brainDir||isProtectedBrain(brainDir)||hasPagingLease(brainDir))return;for(const[k,v]of[...itemsCache])v.brainDir===brainDir&&v.bytes>MAX_ITEMS_CACHE_BYTES&&deleteItemsCacheKey(k);const cap=protectedBrains.size>0||pagingLeaseBrains.size>0?MAX_PROTECTED_ITEMS_CACHE_BYTES:MAX_ITEMS_CACHE_BYTES;for(let pass=0;pass<=1&&itemsCacheBytes>cap;pass++)for(const[k,v]of[...itemsCache]){if(itemsCacheBytes<=cap)break;entryTier(v.brainDir,!1)<=pass&&deleteItemsCacheKey(k)}}function clearPagingBrain(brainDir){if(brainDir){const timer=pagingLeaseBrains.get(brainDir);if(!timer)return;clearTimeout(timer),pagingLeaseBrains.delete(brainDir),rebudgetTranscriptBrain(brainDir),rebudgetItemsBrain(brainDir);return}const prevs=[...pagingLeaseBrains.keys()];for(const timer of pagingLeaseBrains.values())clearTimeout(timer);pagingLeaseBrains.clear();for(const prev of prevs)rebudgetTranscriptBrain(prev),rebudgetItemsBrain(prev)}function pinPagingBrain(brainDir,ms=PAGING_LEASE_MS){if(!brainDir)return;const prev=pagingLeaseBrains.get(brainDir);prev&&(clearTimeout(prev),pagingLeaseBrains.delete(brainDir));for(;pagingLeaseBrains.size>=MAX_PAGING_LEASE_BRAINS;){const oldest=pagingLeaseBrains.keys().next().value;clearPagingBrain(oldest)}const timer=setTimeout(()=>clearPagingBrain(brainDir),Math.max(1,ms));timer.unref?.(),pagingLeaseBrains.set(brainDir,timer)}function protectBrainDir(brainDir,on){if(!brainDir)return;const n=protectedBrains.get(brainDir)||0;on?protectedBrains.set(brainDir,n+1):n<=1?(protectedBrains.delete(brainDir),rebudgetTranscriptBrain(brainDir),rebudgetItemsBrain(brainDir)):protectedBrains.set(brainDir,n-1)}function isProtectedBrain(brainDir){return!!(brainDir&&protectedBrains.has(brainDir))}function entryTier(brainDir,cold){return isProtectedBrain(brainDir)?3:hasPagingLease(brainDir)?2:cold?0:1}function saveItemsSnapshot(cacheKey,snapshot,slot,brainDir=""){if(slot){const prevKey=itemsCacheSlots.get(slot);prevKey&&prevKey!==cacheKey&&deleteItemsCacheKey(prevKey)}const tier=entryTier(brainDir,!1),ordinary=tier<2,cap=ordinary?MAX_ITEMS_CACHE_BYTES:MAX_PROTECTED_ITEMS_CACHE_BYTES;if(deleteItemsCacheKey(cacheKey),snapshot.bytes>cap)return;let smallBytes=0;for(const v of itemsCache.values())v.bytes<=SMALL_ITEMS_BYTES&&(smallBytes+=v.bytes);const incomingLarge=snapshot.bytes>LARGE_ITEMS_BYTES,bytesFit=()=>itemsCacheBytes+snapshot.bytes<=cap,fits=()=>itemsCache.size<MAX_ITEMS_CACHE&&bytesFit(),evictAtPass=(pass,protectSmall)=>{for(const[k,v]of itemsCache){if(fits())break;if(entryTier(v.brainDir,!1)>pass)continue;const isSmall=v.bytes<=SMALL_ITEMS_BYTES;if(protectSmall&&isSmall&&!bytesFit()&&smallBytes<=SMALL_ITEMS_QUOTA_BYTES)continue;deleteItemsCacheKey(k),isSmall&&(smallBytes-=v.bytes)}};for(let pass=0;pass<=tier&&!fits();pass++)evictAtPass(pass,incomingLarge),!fits()&&!ordinary&&evictAtPass(pass,!1);fits()&&(snapshot.slot=slot||"",snapshot.brainDir=brainDir||"",itemsCache.set(cacheKey,snapshot),itemsCacheBytes+=snapshot.bytes,slot&&itemsCacheSlots.set(slot,cacheKey))}function lookupCachedItem(cacheKey,steps,itemId,immutablePrefix,turnEnded){const cached=itemsCache.get(cacheKey);if(!cached)return null;const prefixLimit=Number.isInteger(immutablePrefix)?Math.max(0,Math.min(immutablePrefix,steps.length)):steps.length;if(prefixLimit!==steps.length||steps.length!==cached.stepCount||!stepsPrefixMatchesIds(steps,cached.stepIds,cached.stepCount,cached.stepsRef))return null;if(itemsCache.delete(cacheKey),itemsCache.set(cacheKey,cached),turnEnded===!0&&cached.pendingReply&&cached.pendingReply.index<prefixLimit&&`${cached.pendingReply.line}#turn_duration`===itemId)return makeTurnDuration(cached.pendingReply);const found=cached.items.find(it=>it.id===itemId);if(!found||found.full_size!=null||found.truncated||found.task?.truncated||found[EXTERNAL_OUTPUT_META])return null;if(found.kind==="tool_result")for(let i=0;i<steps.length;i++){const s=steps[i];if(s&&(typeof s.step_index=="number"?s.step_index:i)+1===found.seq&&hasExternalOutput(s))return null}return found}function pos(...a){for(const v of a)if(typeof v=="number"&&Number.isFinite(v)&&v>0)return Math.trunc(v);return 0}function stepModel(s){const m=typeof s.model=="string"?s.model.trim():"";return!m||m[0]==="<"&&m.endsWith(">")?"":m}function stepUsage(s,model){const u=s.usage&&typeof s.usage=="object"?s.usage:{},i=pos(s.input_tokens,u.input_tokens),o=pos(s.output_tokens,u.output_tokens),r=pos(s.cache_read_tokens,s.cache_read_input_tokens,u.cache_read_tokens,u.cache_read_input_tokens),w1=pos(s.cache_write_1h_tokens,u.cache_write_1h_tokens),w=Math.max(pos(s.cache_write_tokens,s.cache_creation_input_tokens,u.cache_write_tokens,u.cache_creation_input_tokens),w1),win=pos(s.context_window,s.model_context_window,u.context_window,u.model_context_window);return!i&&!o&&!r&&!w?{win}:{usage:{...model?{model}:{},...i?{in:i}:{},...o?{out:o}:{},...r?{cache_read:r}:{},...w?{cache_write:w}:{},...w1?{cache_write_1h:w1}:{}},ctx:i+r+w,out:o,win}}const SYSTEM_MESSAGE_RE=/(?:^|\n)<SYSTEM_MESSAGE>\n\[Message\] [^\n]*?\bsender=(\S+)[^\n]*? content=([\s\S]*)$/;function systemMessageTask(content){const m=typeof content=="string"?SYSTEM_MESSAGE_RE.exec(content):null;if(!m)return;const sender=m[1],task=/\/(task-\d+)$/.exec(sender);let body=m[2].replace(/\s*<\/SYSTEM_MESSAGE>\s*$/,"").trim();const idle=/^Subagent (\S+) has gone idle\. This was the subagent's most recent response:\s*/.exec(body);if(idle&&(body=body.slice(idle[0].length)),task){const exit=/^Command exited with code (-?\d+)\./m.exec(body),first=body.split(`
`,1)[0];return body=body.replace(/^Task id "[^"]*" [^\n]*with result:\s*/,""),{kind:"task",status:/finished with result/.test(first)?exit&&+exit[1]?"failed":"completed":/cancel/.test(first)?"stopped":/still running/.test(first)?"running":"",title:task[1],task_id:sender,...exit?{exit_code:+exit[1]}:{},detail:body}}return{kind:sender==="system"&&!idle?"task":"agent",status:idle?"completed":"",title:snippet(body.replace(/^\[Notice\]\s*/,"").split(`
`).find(l=>l.trim())??""),...idle||sender!=="system"?{task_id:idle?.[1]??sender}:{},detail:body}}function promptNoticeItem(line,seq,text,ts){return{id:`${line}#1`,seq,role:"system",kind:"notice",text,ts}}function userTurnItemId(line,text,step,includeMedia){if(text)return`${line}#0`;if(includeMedia&&Array.isArray(step.media)){const idx=step.media.findIndex(isImageReference);if(idx>=0)return`${line}#media${idx}`}return""}function makeTurnDuration(reply){const{seq,ts,line,userItemId}=reply;return{id:`${line}#turn_duration`,seq,ts,role:"system",kind:"turn_duration",turn_duration:{duration_ms:0,source:"agy_turn_end",parent_uuid:line,...userItemId?{user_item_id:userItemId}:{}}}}function insertTurnDuration(items,reply){let at=items.length;for(;at>0&&items[at-1].seq>reply.seq;)at--;items.splice(at,0,makeTurnDuration(reply))}function finishTurnDuration(result,reply,turnEnded,prefixLimit){if(turnEnded!==!0||!reply||reply.index>=prefixLimit)return result;const items=result.items.slice();return insertTurnDuration(items,reply),{...result,items}}const PLAN_STATUSES=new Set(["pending","in_progress","done","skipped","failed"]),PLAN_CURRENT_MAX=120,PLAN_ITEMS_MAX=12;function isUpdateStepsTool(name){if(typeof name!="string")return!1;const n=name.trim();return n==="update_steps"||n==="default_api:update_steps"}function planLine(title){let t=title.trim();const nl=t.search(/[\r\n]/);nl>=0&&(t=t.slice(0,nl).trim());const c=[...t];return c.length>PLAN_CURRENT_MAX?c.slice(0,PLAN_CURRENT_MAX-1).join("")+"\u2026":t}function windowPlanItems(items){if(items.length<=PLAN_ITEMS_MAX)return items;let a=items.findIndex(x=>x.status==="in_progress");a<0&&(a=items.findIndex(x=>x.status==="pending"||x.status==="failed")),a<0&&(a=items.length-1);const s=Math.max(0,Math.min(a-3,items.length-PLAN_ITEMS_MAX));return items.slice(s,s+PLAN_ITEMS_MAX)}function samePlanItems(a,b){const la=a?.length||0,lb=b?.length||0;if(la!==lb)return!1;for(let i=0;i<la;i++)if(a[i].text!==b[i].text||a[i].status!==b[i].status)return!1;return!0}function parseUpdateSteps(args){if(!args||typeof args!="object"||Array.isArray(args))return null;let list=args.steps;if(typeof list=="string")try{list=JSON.parse(list)}catch{return null}if(!Array.isArray(list))return null;let done=0,current="";const items=[];for(const item of list){if(!item||typeof item!="object"||Array.isArray(item)||typeof item.title!="string"||!item.title.trim()||typeof item.status!="string")return null;const st=item.status.trim();if(!PLAN_STATUSES.has(st))return null;const text=planLine(item.title);st==="done"?done++:st==="in_progress"&&!current&&(current=text),text&&items.push({text,status:st})}return{done,total:list.length,current,items:windowPlanItems(items)}}function planResultSucceeded(step){if(!step||step.error)return!1;if(step.status!==void 0&&step.status!==""&&String(step.status).trim().toUpperCase()!=="DONE")return!1;const out=cleanGenericOutput(step.content||"").trim();if(out.startsWith("{"))try{const obj=JSON.parse(out);if(obj&&typeof obj=="object"&&(obj.success===!1||obj.error!==void 0&&obj.error!==null&&obj.error!==""))return!1}catch{}return!0}function planIsoTime(raw){if(typeof raw!="string"||!raw.trim())return"";const ms=Date.parse(raw);return Number.isFinite(ms)?new Date(ms).toISOString():""}function applyPlanCandidate(prev,cand,resultAt,callAt){if(!cand)return prev;if(!cand.total)return;if(prev&&prev.done===cand.done&&prev.total===cand.total&&(prev.current||"")===cand.current&&samePlanItems(prev.items,cand.items))return prev;const at=planIsoTime(resultAt)||planIsoTime(callAt)||new Date().toISOString();return{done:cand.done,total:cand.total,...cand.current?{current:cand.current}:{},at,...cand.items?.length?{items:cand.items}:{}}}const validIdx=n=>Number.isInteger(n)&&n>=0?n:-1,clearPendingIdx=a=>a.length?a.map(e=>e?.s>=0?{...e,s:-1}:e):a;function takePending(a,s){if(!a.length)return;if(s>=0){const i=a.findIndex(e=>e?.s===s);if(i>=0)return a.splice(i,1)[0]}return a.shift()}function stepsToItemsCore(steps,opts={}){const emitTurnEnds=opts.turnEnded!==void 0,summaryOnly=opts.summaryOnly===!0,deferExt=opts.deferExternalSize===!0&&!opts.full,stepOffset=Number.isInteger(opts.stepOffset)?opts.stepOffset:0,captureStateAt=Number.isInteger(opts.captureStateAt)?opts.captureStateAt:-1,captureEndState=opts.captureEndState===!0,resuming=!summaryOnly&&!!opts.resumeState,targetId=summaryOnly?"":typeof opts.targetItemId=="string"&&opts.targetItemId?opts.targetItemId:"",targetMedia=summaryOnly?"":typeof opts.mediaItemId=="string"&&opts.mediaItemId?opts.mediaItemId:"",targeted=!!(targetId||targetMedia),skipCache=opts.skipCache===!0||summaryOnly||targeted||resuming||stepOffset>0,canKeyCache=!skipCache&&typeof opts.cacheKey=="string"&&opts.cacheKey.length>0,cacheSlot=canKeyCache&&typeof opts.cacheSlot=="string"?opts.cacheSlot:"",canWeakCache=!skipCache&&!canKeyCache&&captureStateAt<0&&!captureEndState&&!!steps?.[IMMUTABLE_STEPS]&&(!opts.clientMsgIdFor||typeof opts.clientMsgKey=="string")&&(!opts.isSteeredInput||typeof opts.steeredKey=="string"),weakOptKey=canWeakCache?`${opts.full?1:0}:${opts.includeMedia===!0?1:0}:${opts.brainDir||""}:${opts.clientMsgKey||""}:${opts.steeredKey||""}:${emitTurnEnds?1:0}:${deferExt?1:0}`:"",prefixLimit=Number.isInteger(opts.immutablePrefix)?Math.max(0,Math.min(opts.immutablePrefix,steps.length)):steps.length,absPrefixLimit=stepOffset+prefixLimit;if(canWeakCache){const hit=weakItemsCache.get(steps)?.get(weakOptKey);if(hit)return{hit:finishTurnDuration(hit.result,hit.pendingReply,opts.turnEnded,absPrefixLimit)}}const seed=summaryOnly?opts.summaryState:resuming?opts.resumeState:null;let items=resuming&&Array.isArray(opts.resumeItems)?opts.resumeItems.slice():[],pendingCalls=Array.isArray(seed?.pendingCalls)?seed.pendingCalls.slice():[],maxSeq=seed?.maxSeq??0,lastText=seed?.lastText??"",turnError=seed?.turnError,idleTimeouts=seed?.idleTimeouts??0,afterWork=seed?.afterWork??!1,media,userOrdinal=seed?.userOrdinal??0,delivered=seed?.delivered??"",notified=seed?.notified??!1,turnUser=seed?.turnUser??"",pendingReply=seed?.pendingReply??null,lastOwnerStep=seed?.lastOwnerStep??null;const applyTimeoutStreak=te=>{if(!te)return te;if(isStreamIdleTimeoutText(te.turn_error))return++idleTimeouts>=WEDGED_TIMEOUT_STREAK?wedgedTimeoutError(te):te;return idleTimeouts=0,te},ownerTurnError=()=>{const e=lastOwnerStep?.prompt_notice?.error;if(!e)return;const out={...e,turn_error_after_work:afterWork};return idleTimeouts>=WEDGED_TIMEOUT_STREAK&&isStreamIdleTimeoutText(out.turn_error)?wedgedTimeoutError(out):out};let bytes=0,startIndex=seed&&Number.isInteger(opts.startIndex)?Math.max(0,Math.min(opts.startIndex,steps.length)):0,reusedExactPrefix=!1,tu=seed?.tu?{...seed.tu}:{contextTokens:0,contextWindow:0,outputTokens:0,model:""},compacted=seed?.compacted===!0,compactTurn=seed?.compactTurn===!0,plan,planPending,livePlan;const seedPlan=st=>{plan=st?.plan,planPending=st?.planPending?st.planPending.slice():[],livePlan=st?.livePlan?new Map(st.livePlan):new Map},snapPlan=()=>({plan,planPending:planPending.slice(),livePlan:livePlan.size?[...livePlan]:null}),slimOwnerStep=s=>s?s.prompt_notice?{prompt_notice:s.prompt_notice}:{}:null,captureMapState=()=>({pendingCalls:pendingCalls.slice(),maxSeq,lastText,turnError,idleTimeouts,afterWork,userOrdinal,delivered,notified,turnUser,pendingReply,lastOwnerStep:slimOwnerStep(lastOwnerStep),tu:{...tu},compacted,compactTurn,...snapPlan()});seedPlan(seed);const cpSteps=!summaryOnly&&!targeted&&!resuming&&stepOffset===0&&Array.isArray(opts.checkpointSteps)&&opts.checkpointSteps.length>=2?opts.checkpointSteps:null;let cpCursor=0,cpBlocks=cpSteps?[]:null,curCpBlock=null;const advanceCp=i=>{if(!cpSteps)return;for(;cpCursor<cpSteps.length&&i===cpSteps[cpCursor].stepIndex;){if(curCpBlock){curCpBlock.endPendingReply=pendingReply,curCpBlock.nextStepIndex=i,curCpBlock.nextByteOffset=cpSteps[cpCursor].byteOffset,cpBlocks.push(curCpBlock)}curCpBlock={stepIndex:i,byteOffset:cpSteps[cpCursor].byteOffset,mapState:captureMapState(),endPendingReply:null,nextStepIndex:steps.length,nextByteOffset:opts.checkpointEndByteOffset||0},cpCursor++}};let capturedState=null,capturedItemCount=0,capturedItems=null;captureStateAt===0&&(capturedState=captureMapState(),capturedItemCount=items.length,capturedItems=items.slice());if(canKeyCache&&!cpSteps){const cached=itemsCache.get(opts.cacheKey);if(cached&&!!cached.deferredExt===deferExt){if(itemsCache.delete(opts.cacheKey),itemsCache.set(opts.cacheKey,cached),prefixLimit===steps.length&&steps.length===cached.stepCount&&stepsPrefixMatchesIds(steps,cached.stepIds,cached.stepCount,cached.stepsRef)){const outHit=finishTurnDuration(cached.result,cached.pendingReply,opts.turnEnded,absPrefixLimit);return{hit:captureEndState?{...outHit,rawItems:cached.items,pendingReply:cached.pendingReply,endState:{pendingCalls:cached.pendingCalls.slice(),maxSeq:cached.maxSeq,lastText:cached.lastText,turnError:cached.turnError,afterWork:cached.afterWork,userOrdinal:cached.userOrdinal,delivered:cached.delivered,notified:cached.notified,turnUser:cached.turnUser,pendingReply:cached.pendingReply,lastOwnerStep:cached.lastOwnerStep??null,tu:{...cached.tu},compacted:cached.compacted===!0,compactTurn:cached.compactTurn===!0,plan:cached.plan,planPending:cached.planPending?cached.planPending.slice():[],livePlan:cached.livePlan?cached.livePlan.slice():null}}:outHit}}cached.stepCount>0&&cached.stepCount<=prefixLimit&&!(captureStateAt>0&&captureStateAt<=cached.stepCount)&&stepsPrefixMatchesIds(steps,cached.stepIds,cached.stepCount,cached.stepsRef)&&(items=cached.items.slice(),pendingCalls=cached.pendingCalls.slice(),maxSeq=cached.maxSeq,lastText=cached.lastText,turnError=cached.turnError,idleTimeouts=cached.idleTimeouts??0,afterWork=cached.afterWork,userOrdinal=cached.userOrdinal,delivered=cached.delivered,notified=cached.notified,turnUser=cached.turnUser,pendingReply=cached.pendingReply,lastOwnerStep=cached.lastOwnerStep??null,bytes=cached.bytes,tu={...cached.tu},compacted=cached.compacted===!0,compactTurn=cached.compactTurn===!0,seedPlan(cached),startIndex=cached.stepCount,reusedExactPrefix=cached.stepCount===prefixLimit)}}let prefixSnapshot=null;const snap=()=>({stepIds:captureStepIds(steps,prefixLimit),stepCount:prefixLimit,deferredExt:deferExt,items:items.slice(),pendingCalls:pendingCalls.slice(),maxSeq,lastText,turnError,idleTimeouts,afterWork,userOrdinal,delivered,notified,turnUser,pendingReply,lastOwnerStep:slimOwnerStep(lastOwnerStep),bytes,tu:{...tu},compacted,compactTurn,...snapPlan()});function runStep(i){advanceCp(i);const step=steps[i],itemsBefore=items.length;if(canKeyCache&&(bytes+=16),!step||typeof step!="object"){canKeyCache&&!reusedExactPrefix&&i===prefixLimit-1&&(prefixSnapshot=snap()),captureStateAt>0&&i===captureStateAt-1&&(capturedState=captureMapState(),capturedItemCount=items.length,capturedItems=items.slice());return}const idx=typeof step.step_index=="number"?step.step_index:stepOffset+i,nativeIdx=typeof step.native_step_index=="number"?step.native_step_index:idx,mIdx=validIdx(step.native_step_index)>=0?step.native_step_index:validIdx(step.step_index),seq=idx+1;seq>maxSeq&&(maxSeq=seq);const ts=step.created_at||new Date().toISOString(),identity=step[STEP_IDENTITY]??stepIdentity(step),line=identity?`${seq}@${identity}`:String(seq),autonomous=step.type==="PERSONA_AUTONOMOUS_WAKE";if(autonomous||modelWork(step)){if(delivered&&(notified||autonomous||step[OBSERVED_WAKE])){if(emitTurnEnds&&pendingReply&&pendingReply.index<absPrefixLimit)if(targetId){if(`${pendingReply.line}#turn_duration`===targetId)return{items:[makeTurnDuration(pendingReply)],toSeq:maxSeq,lastText,turnError,usage:tu}}else!targetMedia&&!summaryOnly&&insertTurnDuration(items,pendingReply);pendingReply=null,turnUser="";const wakeId=`${delivered}#-1`;if(targetId){if(wakeId===targetId)return{items:[{id:wakeId,seq,ts,role:"system",kind:"notice",wake:!0,text:"\u540E\u53F0\u4EFB\u52A1\u6709\u66F4\u65B0"}],toSeq:maxSeq,lastText:"",turnError:void 0,usage:tu}}else!targetMedia&&!summaryOnly&&items.push({id:wakeId,seq,ts,role:"system",kind:"notice",wake:!0,text:"\u540E\u53F0\u4EFB\u52A1\u6709\u66F4\u65B0"});lastText="",afterWork=!1,compactTurn=!1,turnError=void 0,lastOwnerStep=null}delivered=completedReply(step)?line:"",notified=!1}if(step.type==="PLANNER_RESPONSE"||step.type==="USER_INPUT"||step.type==="ERROR_MESSAGE")pendingCalls.length=0,planPending.length=0;else if(step.type!=="GENERIC")pendingCalls=clearPendingIdx(pendingCalls),planPending=clearPendingIdx(planPending);if(targeted&&!(targetId?targetId.startsWith(`${line}#`):targetMedia.startsWith(`${line}#`))){switch(step.type){case"USER_INPUT":{if(step.source&&step.source!=="USER_EXPLICIT")break;const text=cleanUserText(step.content),compactCmd=isCompactCommand(text);userOrdinal++;const msgId=typeof step.client_msg_id=="string"&&step.client_msg_id||opts.clientMsgIdFor?.(nativeIdx,text,userOrdinal,step.created_at),isQueued=!compactCmd&&(step.steered===!0||opts.isSteeredInput?.(nativeIdx,text,userOrdinal,msgId)===!0);if(!isQueued&&emitTurnEnds&&pendingReply&&pendingReply.index<absPrefixLimit&&targetId===`${pendingReply.line}#turn_duration`)return{items:[makeTurnDuration(pendingReply)],toSeq:maxSeq,lastText,turnError,usage:tu};pendingReply=null,delivered="",notified=!1,compactTurn=compactCmd,(!isQueued||step.prompt_notice?.error)&&(lastOwnerStep=step),turnError=ownerTurnError(),isQueued?!turnUser&&targetId.endsWith("#turn_duration")&&(turnUser=userTurnItemId(line,text,step,opts.includeMedia===!0)):(turnUser=!compactCmd&&targetId.endsWith("#turn_duration")?userTurnItemId(line,text,step,opts.includeMedia===!0):"",compactCmd||(lastText=""),afterWork=!1);break}case"CHECKPOINT":tu.contextTokens=0,compacted=!0,delivered&&(compactTurn=!0);break;case"PLANNER_RESPONSE":{turnError=void 0;const model=stepModel(step),tok=stepUsage(step,model);model&&tu.model&&model.toLowerCase()!==tu.model.toLowerCase()&&(tu.contextWindow=0),model&&(tu.model=model),tok.win&&(tu.contextWindow=tok.win),tok.usage&&(tok.ctx&&(tu.contextTokens=tok.ctx,compacted=!1),tok.out&&(tu.outputTokens+=tok.out)),typeof step.content=="string"&&step.content.trim()&&(compactTurn||(lastText="1"),afterWork=!0);const calls=Array.isArray(step.tool_calls)?step.tool_calls:[];if(calls.length){afterWork=!0;for(let k=0;k<calls.length;k++){const tc=calls[k];!tc||typeof tc!="object"||typeof tc[LIVE_TOOL_USE_ID]=="string"&&tc[LIVE_TOOL_USE_ID]||pendingCalls.push({callId:`call_${line}_${k}`,idx,s:mIdx>=0?mIdx+1+k:-1})}}pendingReply=completedReply(step)&&!step.prompt_notice?.error?{index:stepOffset+i,seq,ts,line,userItemId:turnUser}:null;break}case"GENERIC":pendingReply=null,afterWork=!0,typeof step[LIVE_TOOL_USE_ID]=="string"&&step[LIVE_TOOL_USE_ID]||takePending(pendingCalls,mIdx);break;case"ERROR_MESSAGE":pendingReply=null;break;case"SYSTEM_MESSAGE":notified=!!delivered;break;default:break}return}switch(step.type){case"USER_INPUT":{if(step.source&&step.source!=="USER_EXPLICIT")break;const text=cleanUserText(step.content),compactCmd=isCompactCommand(text);userOrdinal++;const msgId=typeof step.client_msg_id=="string"&&step.client_msg_id||opts.clientMsgIdFor?.(nativeIdx,text,userOrdinal,step.created_at),isQueued=!compactCmd&&(step.steered===!0||opts.isSteeredInput?.(nativeIdx,text,userOrdinal,msgId)===!0);if(!isQueued&&emitTurnEnds&&pendingReply&&pendingReply.index<absPrefixLimit)if(targetId){if(`${pendingReply.line}#turn_duration`===targetId)return{items:[makeTurnDuration(pendingReply)],toSeq:maxSeq,lastText,turnError,usage:tu}}else!targetMedia&&!summaryOnly&&insertTurnDuration(items,pendingReply);if(pendingReply=null,delivered="",notified=!1,compactTurn=compactCmd,step.prompt_notice?.error&&applyTimeoutStreak({...step.prompt_notice.error,turn_error_after_work:!1}),(!isQueued||step.prompt_notice?.error)&&(lastOwnerStep=step),isQueued||(turnUser="",compactCmd||(lastText=""),afterWork=!1),turnError=isQueued?ownerTurnError()||turnError:ownerTurnError(),summaryOnly)break;const userStart=items.length,user={seq,role:"user",ts,...msgId?{client_msg_id:msgId}:{},...isQueued?{queued:!0}:{}};if(compactCmd)items.push({id:`${line}#0`,seq,role:"system",kind:"notice",text:"\u538B\u7F29\u4E0A\u4E0B\u6587",ts,...msgId?{client_msg_id:msgId}:{}});else{if(text){const item={id:`${line}#0`,kind:"text",text,...user};items.push(opts.full?item:light(item))}if(opts.includeMedia===!0&&Array.isArray(step.media)){const attached=attachedImagePaths(text);for(const[index,entry]of step.media.entries()){if(!isImageReference(entry))continue;const path=entry.uri&&localMediaPath(entry.uri);if(path&&attached.has(path))continue;const id=`${line}#media${index}`;items.push({id,kind:"image",...user,image:{mime:entry.mime_type,data:"",lazy:!0}}),opts.mediaItemId===id&&(media=entry)}}(!isQueued||!turnUser)&&items[userStart]?.role==="user"&&(turnUser=items[userStart].id)}step.prompt_notice&&(items.push(promptNoticeItem(line,seq,step.prompt_notice.text,step.prompt_notice.ts)),step.prompt_notice.error&&(turnError=ownerTurnError()));break}case"CHECKPOINT":{const pre=stepUsage(step,stepModel(step)).ctx||tu.contextTokens;if(tu.contextTokens=0,compacted=!0,idleTimeouts=0,delivered&&(compactTurn=!0),summaryOnly)break;items.push({id:`${line}#0`,seq,role:"system",kind:"notice",text:"\u4E0A\u4E0B\u6587\u5DF2\u538B\u7F29",ts,...pre>0?{compact:{pre_tokens:pre}}:{}});break}case"PLANNER_RESPONSE":{turnError=void 0,completedReply(step)&&!step.prompt_notice?.error&&(idleTimeouts=0);const model=stepModel(step),tok=stepUsage(step,model),calls=Array.isArray(step.tool_calls)?step.tool_calls:[];model&&tu.model&&model.toLowerCase()!==tu.model.toLowerCase()&&(tu.contextWindow=0),model&&(tu.model=model),tok.win&&(tu.contextWindow=tok.win),tok.usage&&(tok.ctx&&(tu.contextTokens=tok.ctx,compacted=!1),tok.out&&(tu.outputTokens+=tok.out));if(calls.length){afterWork=!0;for(let k=0;k<calls.length;k++){const tc=calls[k];if(!tc||typeof tc!="object")continue;const cid=typeof tc[LIVE_TOOL_USE_ID]=="string"&&tc[LIVE_TOOL_USE_ID]?tc[LIVE_TOOL_USE_ID]:"",cand=isUpdateStepsTool(tc.name)?parseUpdateSteps(tc.args):null;if(cid){if(cand){livePlan.delete(cid),livePlan.set(cid,{plan:cand,callAt:step.created_at});if(livePlan.size>64)livePlan.delete(livePlan.keys().next().value)}}else{const s=mIdx>=0?mIdx+1+k:-1;planPending.push(cand?{plan:cand,callAt:step.created_at,s}:{s})}}}if(summaryOnly){typeof step.content=="string"&&step.content.trim()&&(compactTurn||(lastText=assistantPreview(cleanAssistantText(step.content.trim()))??lastText),afterWork=!0),turnError=ownerTurnError();break}let sub=0,su=tok.usage?[tok.usage]:void 0;const add=it=>{model&&(it.model=model),su&&(it.usage=su,su=void 0),items.push(opts.full?it:light(it))};if(typeof step.thinking=="string"&&step.thinking.trim()&&add({id:`${line}#${sub++}`,seq,role:"assistant",kind:"thinking",text:step.thinking.trim(),ts}),typeof step.content=="string"&&step.content.trim()){const text=cleanAssistantText(step.content.trim());compactTurn||(lastText=assistantPreview(text)??lastText),afterWork=!0,add({id:`${line}#${sub++}`,seq,role:"assistant",kind:"text",text,ts})}for(let k=0;k<calls.length;k++){const tc=calls[k];if(!tc||typeof tc!="object")continue;const explicitCallId=typeof tc[LIVE_TOOL_USE_ID]=="string"&&tc[LIVE_TOOL_USE_ID]?tc[LIVE_TOOL_USE_ID]:"",callId=explicitCallId||`call_${line}_${k}`,{toolName,toolInput}=mapToolCall(tc.name||"tool",tc.args);explicitCallId||pendingCalls.push({callId,idx,s:mIdx>=0?mIdx+1+k:-1}),add({id:`${line}#${sub++}`,seq,role:"assistant",kind:"tool_use",tool_name:toolName,tool_input:toolInput,tool_use_id:callId,ts})}turnError=ownerTurnError(),pendingReply=completedReply(step)&&!step.prompt_notice?.error?{index:stepOffset+i,seq,ts,line,userItemId:turnUser}:null;break}case"GENERIC":{pendingReply=null,afterWork=!0,lastOwnerStep?.prompt_notice?.error&&(turnError=ownerTurnError());const explicitCallId=typeof step[LIVE_TOOL_USE_ID]=="string"&&step[LIVE_TOOL_USE_ID]?step[LIVE_TOOL_USE_ID]:"",planEntry=explicitCallId?livePlan.get(explicitCallId):takePending(planPending,mIdx);if(explicitCallId&&planEntry&&livePlan.delete(explicitCallId),planEntry?.plan&&planResultSucceeded(step)&&(plan=applyPlanCandidate(plan,planEntry.plan,step.created_at,planEntry.callAt)),summaryOnly)break;const paired=explicitCallId?void 0:takePending(pendingCalls,mIdx),callId=explicitCallId||(paired?paired.callId:`call_${line}_0`);let rawOut=step.error||step.content||"",extSize=0,extMeta=null;if(hasExternalOutput(step)&&opts.brainDir){const outFile=join(opts.brainDir,".system_generated","steps",String(nativeIdx),"output.txt");if(opts.full){if(existsSync(outFile))try{rawOut=readFileSync(outFile,"utf8")}catch{}}else if(deferExt)extMeta={file:outFile,terminal:isTerminalGenericStep(step)};else{const terminal=isTerminalGenericStep(step),now=Date.now(),cachedSize=getCachedExtSize(outFile,terminal,now);if(cachedSize!==void 0)extSize=cachedSize;else try{const st=statSync(outFile);st.isFile()&&st.size>0&&(extSize=st.size,saveCachedExtSize(outFile,terminal,st,now))}catch{}}}const text=step.error?String(step.error):cleanGenericOutput(rawOut),isError=!!step.error||step.status==="ERROR",baseItem={id:`${line}#0`,seq,role:"user",kind:"tool_result",tool_use_id:callId,text,is_error:isError,ts};let resItem=opts.full?baseItem:light(baseItem);extSize>0&&(!resItem.full_size||extSize>resItem.full_size)&&(resItem={...resItem,full_size:extSize}),extMeta&&Object.defineProperty(resItem,EXTERNAL_OUTPUT_META,{value:extMeta});if(items.push(resItem),opts.includeMedia===!0&&Array.isArray(step.media))for(const[index,entry]of step.media.entries()){if(!isImageReference(entry))continue;const id=`${line}#media${index}`;items.push({id,seq,role:"assistant",kind:"image",tool_use_id:callId,ts,image:{mime:entry.mime_type,data:"",lazy:!0}}),opts.mediaItemId===id&&(media=entry)}break}case"SYSTEM_MESSAGE":{if(notified=!!delivered,summaryOnly)break;const task=systemMessageTask(step.content);if(task){const size=Buffer.byteLength(task.detail),cut=!opts.full&&size>PAGE_TEXT;items.push({id:`${line}#0`,seq,role:"system",kind:"notice",text:[task.kind==="agent"?task.status?"\u5B50 Agent \u5B8C\u6210":"\u5B50 Agent":"",task.title].filter(Boolean).join(" \xB7 "),task:cut?{...task,detail:clipTo(task.detail,PAGE_TEXT)}:task,...cut?{full_size:size}:{},ts})}break}case"PERSONA_MODE_NOTICE":{if(summaryOnly)break;const item={id:`${line}#0`,seq,role:"system",kind:"notice",text:String(step.content||""),ts};items.push(opts.full?item:light(item));break}case"ERROR_MESSAGE":{if(pendingReply=null,isInterruptedErrorStep(step)){if(!summaryOnly){const owner=lastOwnerStep;owner&&!owner.prompt_notice&&!lastText&&items.push(promptNoticeItem(line,seq,"\u5DF2\u4E2D\u65AD",ts))}break}const text=step.error||step.content||"Error";if(turnError=applyTimeoutStreak({turn_error:String(text),...step.turn_error,turn_error_after_work:afterWork}),summaryOnly)break;const message=step.local_notice||String(text).startsWith("API Error:")?String(text):`API Error: ${text}`;items.push({id:`${line}#0`,seq,role:"assistant",kind:"text",text:message,ts});break}default:break}if(targetId){for(let j=itemsBefore;j<items.length;j++)if(items[j].id===targetId)return{items:[items[j]],toSeq:maxSeq,lastText,turnError,usage:tu}}else if(targetMedia&&media)return{items:[],toSeq:maxSeq,lastText,turnError,usage:tu,media};if(canKeyCache)for(let j=itemsBefore;j<items.length;j++)bytes+=itemWeight(items[j]);canKeyCache&&!reusedExactPrefix&&i===prefixLimit-1&&prefixLimit<steps.length&&(prefixSnapshot=snap()),captureStateAt>0&&i===captureStateAt-1&&(capturedState=captureMapState(),capturedItemCount=items.length,capturedItems=items.slice())}function finish(){const result={items,toSeq:maxSeq,lastText,turnError,usage:tu,...idleTimeouts?{idleTimeouts}:{},...compacted?{compacted:!0}:{},...plan?{plan}:{},...media?{media}:{},...summaryOnly?{summaryState:{maxSeq,lastText,turnError,idleTimeouts,afterWork,userOrdinal,delivered,notified,lastOwnerStep:slimOwnerStep(lastOwnerStep),tu:{...tu},compacted,compactTurn,...snapPlan()}}:{}};if(canKeyCache&&!reusedExactPrefix&&prefixLimit>0)prefixLimit===steps.length?saveItemsSnapshot(opts.cacheKey,{stepIds:captureStepIds(steps,steps.length),stepsRef:steps[IMMUTABLE_STEPS]?new WeakRef(steps):void 0,stepCount:steps.length,deferredExt:deferExt,items,pendingCalls,maxSeq,lastText,turnError,afterWork,userOrdinal,delivered,notified,turnUser,pendingReply,lastOwnerStep:slimOwnerStep(lastOwnerStep),bytes,tu,compacted,compactTurn,...snapPlan(),result},cacheSlot,opts.brainDir):prefixSnapshot&&(prefixSnapshot.result={items:prefixSnapshot.items,toSeq:prefixSnapshot.maxSeq,lastText:prefixSnapshot.lastText,turnError:prefixSnapshot.turnError,usage:prefixSnapshot.tu,...prefixSnapshot.compacted?{compacted:!0}:{},...prefixSnapshot.plan?{plan:prefixSnapshot.plan}:{}},saveItemsSnapshot(opts.cacheKey,prefixSnapshot,cacheSlot,opts.brainDir));else if(canWeakCache){let byOpt=weakItemsCache.get(steps);for(byOpt||weakItemsCache.set(steps,byOpt=new Map),byOpt.delete(weakOptKey),byOpt.set(weakOptKey,{result,pendingReply});byOpt.size>16;)byOpt.delete(byOpt.keys().next().value)}const out=targetId?opts.turnEnded===!0&&pendingReply&&pendingReply.index<absPrefixLimit&&`${pendingReply.line}#turn_duration`===targetId?{...result,items:[makeTurnDuration(pendingReply)]}:{...result,items:[]}:finishTurnDuration(result,pendingReply,opts.turnEnded,absPrefixLimit);let finalizedCheckpoints;if(cpBlocks){if(curCpBlock){curCpBlock.endPendingReply=pendingReply,curCpBlock.nextStepIndex=steps.length,curCpBlock.nextByteOffset=opts.checkpointEndByteOffset||0,cpBlocks.push(curCpBlock)}const emittedTurnEnds=new Set;for(let k=0;k<items.length;k++)items[k]?.kind==="turn_duration"&&emittedTurnEnds.add(items[k].id);for(const b of cpBlocks){const s0=steps[b.stepIndex],s1=steps[b.nextStepIndex-1];b.minStepSeq=(typeof s0?.step_index=="number"?s0.step_index:b.stepIndex)+1,b.maxStepSeq=(typeof s1?.step_index=="number"?s1.step_index:b.nextStepIndex-1)+1,b.itemStartSeq=0,b.itemEndSeq=0,b.itemCount=0,b.pagePromptCount=0,b.hasUnclosedTailReply=!!(b.endPendingReply&&pendingReply&&b.endPendingReply===pendingReply),b.closedPendingReply=b.endPendingReply&&emittedTurnEnds.has(`${b.endPendingReply.line}#turn_duration`)?b.endPendingReply:null,delete b.endPendingReply}let bi=0;for(let k=0;k<items.length;k++){const it=items[k];if(!it)continue;for(;bi+1<cpBlocks.length&&it.seq>cpBlocks[bi].maxStepSeq;)bi++;const blk=cpBlocks[bi];if(!blk)break;blk.itemCount++,blk.itemStartSeq===0&&(blk.itemStartSeq=it.seq),it.seq>blk.itemEndSeq&&(blk.itemEndSeq=it.seq);const prev=items[k-1];it.role==="user"&&(it.kind==="text"||it.kind==="image")&&!(prev?.role==="user"&&(prev?.kind==="text"||prev?.kind==="image")&&prev?.seq===it.seq)&&isPagePrompt(it)&&blk.pagePromptCount++}finalizedCheckpoints=cpBlocks}return capturedState||captureEndState||finalizedCheckpoints?{...out,...capturedState?{capturedState,capturedItemCount,capturedItems}:{},...captureEndState?{rawItems:result.items,pendingReply,endState:captureMapState()}:{},...finalizedCheckpoints?{checkpoints:finalizedCheckpoints}:{}}:out}return{startIndex,runStep,finish}}function stepsToItems(steps,opts={}){const r=stepsToItemsCore(steps,opts);if(r.hit)return r.hit;for(let i=r.startIndex;i<steps.length;i++){const early=r.runStep(i);if(early)return early}return r.finish()}async function stepsToItemsAsync(steps,opts={}){const prio=normalizePriority(opts.priority??"normal"),ctrl=opts._ctrl||{prio,signal:opts.signal,wake:null,onPromote:null};if(ctrl.signal?.aborted)throw abortErr(ctrl.signal);const endHigh=prio>=2?beginHighWork():null;try{const r=stepsToItemsCore(steps,opts);if(r.hit)return r.hit;let t0=Date.now();for(let i=r.startIndex;i<steps.length;i++){const early=r.runStep(i);if(early)return early;(((i+1)&7)===0||steps[i]?.type==="GENERIC")&&(ctrl.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return r.finish()}finally{endHigh?.()}}const transcriptCache=new Map,transcriptRevisions=new Map,targetVerifyState=new Map,checkpointIndexes=new Map,MAX_CACHED_TRANSCRIPTS=128,MAX_TRANSCRIPT_REVISIONS=256,MAX_TRANSCRIPT_CACHE_BYTES=64*1024*1024,MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT=128*1024*1024,MAX_TRANSCRIPT_CACHE_WEIGHT=256*1024*1024,SMALL_TRANSCRIPT_BYTES=2*1024*1024,LARGE_TRANSCRIPT_BYTES=8*1024*1024,SMALL_TRANSCRIPT_QUOTA_BYTES=16*1024*1024,SMALL_TRANSCRIPT_QUOTA_WEIGHT=48*1024*1024,HUGE_TRANSCRIPT_READ_BYTES=16*1024*1024,TAIL_ANCHOR_BYTES=4096,FULL_PREFIX_VERIFY_BYTES=64*1024,VERIFY_EVERY_APPENDS=32,VERIFY_EVERY_MS=6e4,DEFERRED_VERIFY_IDLE_MS=1e4,SAMPLED_VERIFY_MIN_BYTES=8*1024*1024,MAX_INTERIOR_ANCHORS=7,SAMPLED_VERIFY_EVERY_APPENDS=64,SAMPLED_VERIFY_EVERY_MS=12e4,CHECKPOINT_STEP_STRIDE=512,MAX_CHECKPOINT_INDEXES=64,MAX_CHECKPOINT_INDEX_BYTES=8*1024*1024,RACY_SUBSEC_MS=25,RACY_SEC_MS=1e3;let transcriptCacheBytes=0,transcriptCacheWeight=0,transcriptReadSerial=0,checkpointIndexBytes=0,sampledVerifyMinBytes=SAMPLED_VERIFY_MIN_BYTES;function setSampledVerifyMinBytes(bytes){sampledVerifyMinBytes=typeof bytes=="number"&&bytes>0?bytes:SAMPLED_VERIFY_MIN_BYTES}function resolveSampledMinBytes(opts){return typeof opts?.sampledVerifyMinBytes=="number"&&opts.sampledVerifyMinBytes>0?opts.sampledVerifyMinBytes:sampledVerifyMinBytes}function createAnchorState(minBytes=sampledVerifyMinBytes){const baseStride=Math.max(TAIL_ANCHOR_BYTES*2,Math.floor(minBytes/2));return{baseStride,stride:baseStride,nextOffset:baseStride,anchors:[],pending:null}}function cloneAnchorState(st){return st?{baseStride:st.baseStride,stride:st.stride,nextOffset:st.nextOffset,anchors:st.anchors.slice(),pending:st.pending?{offset:st.pending.offset,buf:Buffer.from(st.pending.buf)}:null}:null}function pushInteriorAnchor(st,offset,buf){for(st.anchors.push({offset,len:buf.length,hash:bufferSampleHash(buf)}),st.nextOffset=offset+st.stride;st.anchors.length>MAX_INTERIOR_ANCHORS;){st.stride*=2;const first=st.anchors[0];st.anchors=[first,...st.anchors.slice(1).filter(a=>a.offset%st.stride===0)],st.nextOffset=Math.ceil(st.nextOffset/st.stride)*st.stride}}function feedAnchorState(st,buf,baseOffset){if(!st||!buf||buf.length===0)return st;const endOffset=baseOffset+buf.length;if(st.pending){const need=TAIL_ANCHOR_BYTES-st.pending.buf.length,expectOffset=st.pending.offset+st.pending.buf.length;if(baseOffset!==expectOffset)st.pending=null;else{const take=Math.min(need,buf.length);if(st.pending.buf=Buffer.concat([st.pending.buf,buf.subarray(0,take)]),st.pending.buf.length===TAIL_ANCHOR_BYTES){const done=st.pending;st.pending=null,pushInteriorAnchor(st,done.offset,done.buf)}else return st}}for(;st.nextOffset<endOffset;){const off=st.nextOffset;if(off<baseOffset){st.nextOffset=Math.ceil(baseOffset/st.stride)*st.stride;continue}const relStart=off-baseOffset,avail=buf.length-relStart;if(avail>=TAIL_ANCHOR_BYTES)pushInteriorAnchor(st,off,buf.subarray(relStart,relStart+TAIL_ANCHOR_BYTES));else{st.pending={offset:off,buf:Buffer.from(buf.subarray(relStart))};break}}return st}function verifySampledAnchorsSync(fd,targetSize,state,opts={}){if(!state||targetSize!==state.byteLength||targetSize<=0||!state.headHash||!state.tailAnchor?.length||!state.anchorState)return!1;if(!opts.skipHead){const headLen=Math.min(TAIL_ANCHOR_BYTES,targetSize),headBuf=readRange(fd,0,headLen);if(headBuf.length!==headLen||bufferSampleHash(headBuf)!==state.headHash)return!1}const tailStart=targetSize-state.tailAnchor.length;let tailBuf=null;if(!opts.skipTail&&(tailBuf=readRange(fd,tailStart,state.tailAnchor.length),tailBuf.length!==state.tailAnchor.length||!tailBuf.equals(state.tailAnchor)))return!1;for(const a of state.anchorState.anchors){if(a.offset+a.len>targetSize)return!1;if(tailBuf&&a.offset>=tailStart&&a.offset+a.len<=targetSize){if(bufferSampleHash(tailBuf,a.offset-tailStart,a.offset-tailStart+a.len)!==a.hash)return!1;continue}const buf=readRange(fd,a.offset,a.len);if(buf.length!==a.len||bufferSampleHash(buf)!==a.hash)return!1}return!0}async function verifySampledAnchorsAsync(handle,targetSize,state,ctrl,opts={}){if(!state||targetSize!==state.byteLength||targetSize<=0||!state.headHash||!state.tailAnchor?.length||!state.anchorState)return!1;if(!opts.skipHead){const headLen=Math.min(TAIL_ANCHOR_BYTES,targetSize),headBuf=await readRangeAsync(handle,0,headLen,ctrl);if(headBuf.length!==headLen||bufferSampleHash(headBuf)!==state.headHash)return!1}const tailStart=targetSize-state.tailAnchor.length;let tailBuf=null;if(!opts.skipTail&&(tailBuf=await readRangeAsync(handle,tailStart,state.tailAnchor.length,ctrl),tailBuf.length!==state.tailAnchor.length||!tailBuf.equals(state.tailAnchor)))return!1;for(const a of state.anchorState.anchors){if(a.offset+a.len>targetSize)return!1;if(tailBuf&&a.offset>=tailStart&&a.offset+a.len<=targetSize){if(bufferSampleHash(tailBuf,a.offset-tailStart,a.offset-tailStart+a.len)!==a.hash)return!1;continue}const buf=await readRangeAsync(handle,a.offset,a.len,ctrl);if(buf.length!==a.len||bufferSampleHash(buf)!==a.hash)return!1}return!0}function recordTargetVerified(target,info,fileMeta,byteLength,hash,verifiedAt,metaStable){if(!target||!info||!hash)return;for(targetVerifyState.delete(target),targetVerifyState.set(target,{fileMeta,dev:info.dev,ino:info.ino,byteLength,hash,verifiedAt,metaStable:!!metaStable});targetVerifyState.size>MAX_TRANSCRIPT_REVISIONS;)targetVerifyState.delete(targetVerifyState.keys().next().value)}function clearTargetVerifyState(target){target&&targetVerifyState.delete(target)}function hasTargetVerifyHashConflict(target,state,info,fileMeta){if(!target||!state||!info||Number(info.size)!==state.byteLength)return!1;const shared=targetVerifyState.get(target);if(shared&&shared.dev===info.dev&&shared.ino===info.ino&&shared.fileMeta===fileMeta&&shared.byteLength===state.byteLength&&shared.hash!==state.hash)return!0;const tc=transcriptCache.get(target);return!!(tc&&tc!==state&&tc.dev===info.dev&&tc.ino===info.ino&&tc.fileMeta===fileMeta&&tc.byteLength===state.byteLength&&tc.hash!==state.hash)}function inheritTargetVerification(target,state,info,expectedFileMeta){if(!target||!state||!info)return null;const shared=targetVerifyState.get(target);if(!shared||shared.dev!==info.dev||shared.ino!==info.ino||shared.byteLength!==state.byteLength||shared.hash!==state.hash||shared.fileMeta!==expectedFileMeta)return null;const sameFileMeta=state.fileMeta===expectedFileMeta;if(sameFileMeta&&state.unverifiedAppends===0&&(state.verifiedAt||0)>=shared.verifiedAt&&(state.metaStable||!shared.metaStable))return null;return targetVerifyState.delete(target),targetVerifyState.set(target,shared),shared}function willBeHugeRead(info,fileMeta,state,minBytes){const size=Number(info.size);if(size<=HUGE_TRANSCRIPT_READ_BYTES)return!1;if(!state||state.dev!==info.dev||state.ino!==info.ino||size<state.byteLength)return!0;if(size===state.byteLength)return!(state.byteLength>minBytes&&fileMeta===state.fileMeta&&state.anchorState&&state.hasher);if(size-state.parsedOffset>HUGE_TRANSCRIPT_READ_BYTES)return!0;const anchorStart=state.byteLength-(state.tailAnchor?.length||0);if(state.parsedOffset<anchorStart)return!0;if(state.byteLength>minBytes&&state.anchorState&&state.hasher)return!1;return state.byteLength>HUGE_TRANSCRIPT_READ_BYTES}function deleteCheckpointIndex(target){const old=checkpointIndexes.get(target);old&&(checkpointIndexes.delete(target),checkpointIndexBytes-=old.bytes)}function clearCheckpointIndexes(targetOrBrainDir){if(!targetOrBrainDir){checkpointIndexes.clear(),checkpointIndexBytes=0;return}if(checkpointIndexes.has(targetOrBrainDir)){deleteCheckpointIndex(targetOrBrainDir);return}const p1=targetOrBrainDir.endsWith("/")||targetOrBrainDir.endsWith("\\")?targetOrBrainDir:targetOrBrainDir+sep,p2=targetOrBrainDir.endsWith("/")||targetOrBrainDir.endsWith("\\")?targetOrBrainDir:`${targetOrBrainDir}/`;for(const[k,v]of[...checkpointIndexes])(v.brainDir===targetOrBrainDir||k.startsWith(p1)||k.startsWith(p2))&&deleteCheckpointIndex(k)}function estimateCheckpointIndexBytes(idx){let n=1024;for(const b of idx.blocks||[])n+=512+objWeight(b.mapState);return n}function saveCheckpointIndex(target,index){if(!target||!index||!Array.isArray(index.blocks)||index.blocks.length<2)return;deleteCheckpointIndex(target);const bytes=estimateCheckpointIndexBytes(index);if(bytes>MAX_CHECKPOINT_INDEX_BYTES)return;for(;checkpointIndexes.size>=MAX_CHECKPOINT_INDEXES||checkpointIndexBytes+bytes>MAX_CHECKPOINT_INDEX_BYTES;){const oldest=checkpointIndexes.keys().next();if(oldest.done)break;deleteCheckpointIndex(oldest.value)}index.bytes=bytes,checkpointIndexes.set(target,index),checkpointIndexBytes+=bytes}function getCheckpointIndex(target){const idx=checkpointIndexes.get(target);return idx&&(checkpointIndexes.delete(target),checkpointIndexes.set(target,idx)),idx}function getCachedTranscriptSteps(target,expected){if(!target||!expected)return null;const cached=transcriptCache.get(target);if(!cached||cached.dev!==expected.dev||cached.ino!==expected.ino||cached.byteLength<expected.byteLength||cached.baseSteps.length<expected.stepCount)return null;if(expected.receiptVersion!==void 0&&cached.receiptVersion!==expected.receiptVersion)return null;return touchCachedTranscript(target,cached),cached.baseSteps}function createRawCheckpointTracker(){return{valid:!0,blocks:[],lastStepIdx:-1/0,nextTarget:0}}function trackRawCheckpointWrite(tracker,lineStartOffset,prevLen,out,state,writtenAt,replaced){if(!tracker||!tracker.valid)return;if(state.branch||state.tail||state.restored){tracker.valid=!1,tracker.blocks.length=0;return}if(!replaced&&out.length===prevLen+1&&writtenAt===prevLen){const idx=out[prevLen]?.step_index;if(!Number.isInteger(idx)||idx<=tracker.lastStepIdx){tracker.valid=!1,tracker.blocks.length=0;return}tracker.lastStepIdx=idx,prevLen===tracker.nextTarget&&(tracker.blocks.push({stepIndex:prevLen,byteOffset:lineStartOffset}),tracker.nextTarget=prevLen+CHECKPOINT_STEP_STRIDE);return}if(replaced&&out.length===prevLen&&writtenAt===prevLen-1){const lastBlockStart=tracker.blocks.length?tracker.blocks[tracker.blocks.length-1].stepIndex:0,lastStep=out[prevLen-1];if(!Number.isInteger(lastStep?.step_index)||writtenAt<lastBlockStart||lastStep.step_index!==tracker.lastStepIdx){tracker.valid=!1,tracker.blocks.length=0}return}tracker.valid=!1,tracker.blocks.length=0}function extendTailAnchor(prev,added){if(added.length>=TAIL_ANCHOR_BYTES)return Buffer.from(added.subarray(added.length-TAIL_ANCHOR_BYTES));const keep=Math.min(prev.length,TAIL_ANCHOR_BYTES-added.length);return Buffer.concat([prev.subarray(prev.length-keep),added])}function transcriptEntryWeight(rawSize,baseSteps,committedSteps,committedTail,committedRestored,wakeSteps,tailAnchor){let n=rawSize+baseSteps.length*256+(tailAnchor?.length||0);if(committedSteps&&committedSteps!==baseSteps&&(n+=committedSteps.length*8),Array.isArray(committedTail)&&committedTail.length&&(n+=stepsWeightRange(committedTail)),Array.isArray(committedRestored)&&committedRestored.length&&(n+=committedRestored.length*8),wakeSteps&&wakeSteps!==baseSteps){n+=wakeSteps.length*8;for(let i=0;i<wakeSteps.length;i++)wakeSteps[i]!==baseSteps[i]&&(n+=stepWeight(wakeSteps[i]))}return n}function deleteTranscriptCache(target){const existing=transcriptCache.get(target);existing&&(transcriptCache.delete(target),transcriptCacheBytes-=existing.byteLength,transcriptCacheWeight-=existing.weight)}function updateTranscriptCacheWeight(target,entry){const next=transcriptEntryWeight(entry.byteLength,entry.baseSteps,entry.committedSteps,entry.committedTail,entry.committedRestored,entry.transcript.steps,entry.tailAnchor);if(next===entry.weight)return;const tier=transcriptCacheTier(entry),ordinary=tier<2,weightCap=ordinary?MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT:MAX_TRANSCRIPT_CACHE_WEIGHT;if(transcriptCacheWeight+=next-entry.weight,entry.weight=next,entry.weight>weightCap){deleteTranscriptCache(target);return}let ordinaryWeight=0,smallBytes=0,smallWeight=0;for(const v of transcriptCache.values())transcriptCacheTier(v)<2&&(ordinaryWeight+=v.weight),v.byteLength<=SMALL_TRANSCRIPT_BYTES&&(smallBytes+=v.byteLength,smallWeight+=v.weight);const incomingLarge=entry.byteLength>LARGE_TRANSCRIPT_BYTES,fits=()=>transcriptCacheWeight<=MAX_TRANSCRIPT_CACHE_WEIGHT&&(!ordinary||ordinaryWeight<=MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT),evictAtPass=(pass,protectSmall)=>{for(const[k,v]of transcriptCache){if(fits())break;const otherTier=transcriptCacheTier(v);if(k===target||otherTier>pass)continue;const isSmall=v.byteLength<=SMALL_TRANSCRIPT_BYTES;if(protectSmall&&isSmall&&smallBytes<=SMALL_TRANSCRIPT_QUOTA_BYTES&&smallWeight<=SMALL_TRANSCRIPT_QUOTA_WEIGHT)continue;deleteTranscriptCache(k),otherTier<2&&(ordinaryWeight-=v.weight),isSmall&&(smallBytes-=v.byteLength,smallWeight-=v.weight)}};for(let pass=0;pass<=tier&&!fits();pass++)evictAtPass(pass,incomingLarge),!fits()&&!ordinary&&evictAtPass(pass,!1);fits()||deleteTranscriptCache(target)}function bufferSampleHash(buf,start,end){const sample=start===void 0?buf:buf.subarray(start,end);return createHash("sha256").update(sample).digest("hex")}function readRange(fd,offset,length){if(length<=0)return Buffer.alloc(0);const buf=Buffer.allocUnsafe(length);let done=0;for(;done<length;){const n=readSync(fd,buf,done,length-done,offset+done);if(n<=0)return buf.subarray(0,done);done+=n}return buf}function hashPrefix(fd,size){const hasher=createHash("sha256"),chunk=Buffer.allocUnsafe(Math.min(Math.max(size,1),65536));let pos2=0;for(;pos2<size;){const n=readSync(fd,chunk,0,Math.min(chunk.length,size-pos2),pos2);if(n<=0)break;hasher.update(n===chunk.length?chunk:chunk.subarray(0,n)),pos2+=n}return{hasher,hash:hasher.copy().digest("hex"),bytesRead:pos2}}function reviseTranscript(state,value,safe,...changed){state.revision=createHash("sha256").update(value).digest("hex").slice(0,20),state.safeUpdates=state.safeUpdates!==false&&safe;const updates=new Set(state.updates||[]);for(const list of changed)for(const step of Array.isArray(list)?list:[list])Number.isInteger(step?.step_index)&&updates.add(step.step_index+1);state.updates=[...updates].sort((a,b)=>a-b)}function applyTranscriptLine(line,out,state,onWrite){const trimmed=line.trim();if(trimmed)try{const step=JSON.parse(trimmed),previous=out.at(-1),index=step?.step_index;let at=out.length,replacedFlag=!1;if(Number.isInteger(index)&&Number.isInteger(previous?.step_index)&&index<=previous.step_index){if(step.type==="GENERIC"){const priorIndex=out.findLastIndex(candidate=>candidate.step_index===index&&candidate.type===step.type&&candidate.created_at===step.created_at),prior=out[priorIndex],notice=prior&&priorBackgroundNotice(prior);if(notice){Object.defineProperty(step,backgroundStart,{value:notice}),Object.defineProperty(step,STEP_IDENTITY,{value:prior[STEP_IDENTITY]}),JSON.stringify(prior)!==JSON.stringify(step)&&reviseTranscript(state,trimmed,!prior.media?.length&&!step.media?.length,step),out[priorIndex]=step,state.restored?.includes(prior)&&(state.restored=state.restored.map(candidate=>candidate===prior?step:candidate)),onWrite?.(priorIndex,!0);return}}if(index<=state.restored?.at(-1).step_index){const restored=new Set(state.restored);reviseTranscript(state,trimmed,!1,...state.restored),state.restored=void 0;for(let i=out.length;i--;)restored.has(out[i])&&out.splice(i,1)}const floor=out.findLastIndex(s=>s.step_index<=index);if(index<previous.step_index&&out[floor]?.step_index!==index)at=floor+1,reviseTranscript(state,trimmed,!1,step);else if(index<previous.step_index&&floor>=0&&out[floor].step_index===index&&/^(?:RUNNING|PENDING|IN_PROGRESS|QUEUED)$/i.test(String(out[floor].status||"").trim())&&step.type===out[floor].type&&step.created_at===out[floor].created_at){Object.defineProperty(step,STEP_IDENTITY,{value:out[floor][STEP_IDENTITY]}),JSON.stringify(out[floor])!==JSON.stringify(step)&&reviseTranscript(state,JSON.stringify(step),step.type==="GENERIC"&&!out[floor].media?.length&&!step.media?.length,step),out[floor]=step,onWrite?.(floor,!0);return}else{const replaced=out.splice(out.findLastIndex(s=>s.step_index<index)+1);replacedFlag=replaced.length===1&&index===previous.step_index,index<previous.step_index||step.type!==previous.type||step.created_at!==previous.created_at?(state.branch=createHash("sha256").update(state.branch).update(`
`).update(trimmed).digest("hex").slice(0,20),state.revision="",state.updates=[],state.safeUpdates=!1,state.tail=replaced):JSON.stringify(previous)!==JSON.stringify(step)&&reviseTranscript(state,JSON.stringify(step),step.type==="GENERIC"&&!previous.media?.length&&!step.media?.length,step),at=out.length}}else if(index>state.tail?.at(-1).step_index){const tail=state.tail;if(state.tail=void 0,previous?.step_index<tail.at(-1).step_index){const rest=out.splice(out.findLastIndex(s=>s.step_index<tail[0].step_index)+1);out.push(...[...tail,...rest].sort((a,b)=>a.step_index-b.step_index)),at=out.length,state.restored=tail,reviseTranscript(state,trimmed,!1,tail)}}step&&typeof step=="object"&&Object.defineProperty(step,STEP_IDENTITY,{value:stepIdentity(step,state.branch)}),out.splice(at,0,step),onWrite?.(at,replacedFlag)}catch{}}function applyTranscriptText(text,out,state){for(let p=0;p<=text.length;){const nl=text.indexOf(`
`,p);if(applyTranscriptLine(text.slice(p,nl<0?text.length:nl),out,state),nl<0)break;p=nl+1}}function applyTranscriptBufferSync(buf,start,end,out,state,cpTracker,baseByteOffset=0){for(let p=start;p<end;){const nl=buf.indexOf(10,p),lineEnd=nl>=0&&nl<end?nl:end,prevLen=out.length,lineOff=baseByteOffset+p;applyTranscriptLine(buf.subarray(p,lineEnd).toString("utf8"),out,state,cpTracker?(at,rep)=>trackRawCheckpointWrite(cpTracker,lineOff,prevLen,out,state,at,rep):void 0),p=nl>=0&&nl<end?nl+1:end}}async function applyTranscriptBufferAsync(buf,start,end,out,state,ctrl,cpTracker,baseByteOffset=0){let t0=Date.now(),n=0;for(let p=start;p<end;){const nl=buf.indexOf(10,p),lineEnd=nl>=0&&nl<end?nl:end,lineLen=lineEnd-p,prevLen=out.length,lineOff=baseByteOffset+p;applyTranscriptLine(buf.subarray(p,lineEnd).toString("utf8"),out,state,cpTracker?(at,rep)=>trackRawCheckpointWrite(cpTracker,lineOff,prevLen,out,state,at,rep):void 0),p=nl>=0&&nl<end?nl+1:end,(((++n&7)===0||lineLen>=32768)&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0))&&(await yieldCooperative(ctrl),t0=Date.now())}}async function parseTranscriptBufferAsync(buf,baseSteps,baseBranch,baseNativeRevision,baseTail,baseRestored,ctrl){const lastNl=buf.lastIndexOf(10),completeLen=lastNl>=0?lastNl+1:0,committedSteps=baseSteps?baseSteps.slice():[],committedState={branch:baseBranch||"",revision:baseNativeRevision||"",tail:baseTail,restored:baseRestored},cpTracker=!baseSteps&&completeLen===buf.length?createRawCheckpointTracker():null;completeLen>0&&await applyTranscriptBufferAsync(buf,0,completeLen,committedSteps,committedState,ctrl,cpTracker,0);let out=committedSteps,state=committedState;return completeLen<buf.length&&(out=committedSteps.slice(),state={...committedState},await applyTranscriptBufferAsync(buf,completeLen,buf.length,out,state,ctrl)),Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{out,branch:state.branch,nativeRevision:state.revision,committedSteps,committedBranch:committedState.branch,committedNativeRevision:committedState.revision,committedTail:committedState.tail,committedRestored:committedState.restored,updates:state.updates||[],safeUpdates:state.safeUpdates,completeLen,rawCheckpoints:cpTracker?.valid&&cpTracker.blocks.length>=2?cpTracker.blocks:null}}function parseTranscriptBuffer(buf,baseSteps,baseBranch,baseNativeRevision,baseTail,baseRestored){const lastNl=buf.lastIndexOf(10),completeLen=lastNl>=0?lastNl+1:0,committedSteps=baseSteps?baseSteps.slice():[],committedState={branch:baseBranch||"",revision:baseNativeRevision||"",tail:baseTail,restored:baseRestored},cpTracker=!baseSteps&&completeLen===buf.length?createRawCheckpointTracker():null;completeLen>0&&applyTranscriptBufferSync(buf,0,completeLen,committedSteps,committedState,cpTracker,0);let out=committedSteps,state=committedState;return completeLen<buf.length&&(out=committedSteps.slice(),state={...committedState},applyTranscriptText(buf.subarray(completeLen).toString("utf8"),out,state)),Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{out,branch:state.branch,nativeRevision:state.revision,committedSteps,committedBranch:committedState.branch,committedNativeRevision:committedState.revision,committedTail:committedState.tail,committedRestored:committedState.restored,updates:state.updates||[],safeUpdates:state.safeUpdates,completeLen,rawCheckpoints:cpTracker?.valid&&cpTracker.blocks.length>=2?cpTracker.blocks:null}}function buildWakeTranscript(baseSteps,branch,baseRevision,compact,volatile,receiptInfo,receiptFile,updates={},generation="",updateVersion=0){if(!volatile&&!receiptInfo?.isFile())return{steps:baseSteps,branch,revision:baseRevision,compact,updates,generation,updateVersion};const links=new Set(volatile);if(receiptInfo?.isFile())try{for(const link of readFileSync(receiptFile,"utf8").split(`
`))link&&links.add(link)}catch{}const{steps,witness}=applyWakeReceipts(baseSteps,links);return{steps,branch,revision:witness?`${baseRevision}:wake:${witness}`:baseRevision,compact,updates,generation:witness?[generation,`wake:${witness}`].filter(Boolean).join(":"):generation,updateVersion}}
const activeTranscriptBrains = new Map();

function transcriptCacheTier(entry) {
  return activeTranscriptBrains.has(entry.brainDir) ? 4 : entryTier(entry.brainDir, entry.cold);
}

function protectActiveTranscript(brainDir) {
  activeTranscriptBrains.set(brainDir, (activeTranscriptBrains.get(brainDir) || 0) + 1);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const remaining = activeTranscriptBrains.get(brainDir) - 1;
    if (remaining > 0) {
      activeTranscriptBrains.set(brainDir, remaining);
      return;
    }
    activeTranscriptBrains.delete(brainDir);
    rebudgetTranscriptBrain(brainDir);
  };
}

function rebudgetTranscriptBrain(brainDir) {
  if (activeTranscriptBrains.has(brainDir) || isProtectedBrain(brainDir) || hasPagingLease(brainDir)) return;
  for (const [target, entry] of [...transcriptCache]) {
    if (entry.brainDir === brainDir && transcriptCache.get(target) === entry) storeTranscriptCache(target, entry);
  }
}

function releaseColdTranscriptCaches(brainDir, minBytes = 0) {
  if (!brainDir || activeTranscriptBrains.has(brainDir) || isProtectedBrain(brainDir) || hasPagingLease(brainDir)) return;
  let droppedTranscript = false;
  for (const [target, entry] of [...transcriptCache]) {
    if (entry.brainDir === brainDir && entry.byteLength > minBytes) {
      deleteTranscriptCache(target);
      droppedTranscript = true;
    }
  }
  for (const [key, entry] of [...itemsCache]) {
    if (entry.brainDir === brainDir && (droppedTranscript || minBytes <= 0 || entry.bytes > minBytes)) {
      deleteItemsCacheKey(key);
    }
  }
}

function storeTranscriptCache(target, entry) {
  deleteTranscriptCache(target);
  const tier = transcriptCacheTier(entry);
  const ordinary = tier < 2;
  const weightCap = ordinary ? MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT : MAX_TRANSCRIPT_CACHE_WEIGHT;
  if ((ordinary && entry.byteLength > MAX_TRANSCRIPT_CACHE_BYTES) || entry.weight > weightCap) return;

  // Parsed history stays under one weight limit. Active and watched exports do not compete with ordinary list reads for raw bytes.
  let ordinaryBytes = 0, ordinaryWeight = 0, smallBytes = 0, smallWeight = 0;
  for (const other of transcriptCache.values()) {
    if (transcriptCacheTier(other) < 2) {
      ordinaryBytes += other.byteLength;
      ordinaryWeight += other.weight;
    }
    if (other.byteLength <= SMALL_TRANSCRIPT_BYTES) {
      smallBytes += other.byteLength;
      smallWeight += other.weight;
    }
  }
  const incomingLarge = entry.byteLength > LARGE_TRANSCRIPT_BYTES;
  const bytesAndWeightFit = () =>
    (!ordinary || (ordinaryBytes + entry.byteLength <= MAX_TRANSCRIPT_CACHE_BYTES &&
      ordinaryWeight + entry.weight <= MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT)) &&
    transcriptCacheWeight + entry.weight <= MAX_TRANSCRIPT_CACHE_WEIGHT;
  const fits = () => transcriptCache.size < MAX_CACHED_TRANSCRIPTS && bytesAndWeightFit();
  const evictAtPass = (pass, protectSmall) => {
    for (const [key, other] of transcriptCache) {
      if (fits()) break;
      const otherTier = transcriptCacheTier(other);
      if (otherTier > pass) continue;
      const isSmall = other.byteLength <= SMALL_TRANSCRIPT_BYTES;
      if (protectSmall && isSmall && !bytesAndWeightFit() &&
          smallBytes <= SMALL_TRANSCRIPT_QUOTA_BYTES && smallWeight <= SMALL_TRANSCRIPT_QUOTA_WEIGHT) continue;
      deleteTranscriptCache(key);
      if (otherTier < 2) {
        ordinaryBytes -= other.byteLength;
        ordinaryWeight -= other.weight;
      }
      if (isSmall) {
        smallBytes -= other.byteLength;
        smallWeight -= other.weight;
      }
    }
  };
  for (let pass = 0; pass <= tier && !fits(); pass++) {
    evictAtPass(pass, incomingLarge);
    if (!fits() && !ordinary) evictAtPass(pass, false);
  }
  if (fits()) {
    transcriptCache.set(target, entry);
    transcriptCacheBytes += entry.byteLength;
    transcriptCacheWeight += entry.weight;
  }
}
function forkReplyPosition(itemId,steps){const legacy=!itemId.includes("@"),item=stepsToItems(steps).items.find(entry=>entry.role==="assistant"&&entry.kind==="text"&&(entry.id===itemId||legacy&&entry.id.replace(/@[^#]+/,"")===itemId));return item?steps.findIndex((entry,index)=>entry?.type==="PLANNER_RESPONSE"&&(entry.step_index??index)+1===item.seq):-1}function forkStepIndex(index,trajectory){if(trajectory[index]?.type!=="CORTEX_STEP_TYPE_PLANNER_RESPONSE")return;const nextInput=trajectory.findIndex((entry,position)=>position>index&&entry?.type==="CORTEX_STEP_TYPE_USER_INPUT"&&(!entry.metadata?.source||entry.metadata.source==="CORTEX_STEP_SOURCE_USER_EXPLICIT"));return(nextInput<0?trajectory.length:nextInput)-1}function fileStatKey(info) {
  return [info?.dev, info?.ino, info?.size, info?.mtimeNs, info?.ctimeNs].join(":");
}

function wakeVersion(receiptInfo, volatile) {
  return [fileStatKey(receiptInfo), volatile?.ver ?? volatile?.size].join(":");
}

function transcriptVersion(brainDir, full = false) {
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  let target = file, info;
  try {
    info = statSync(target, { bigint: true });
  } catch {
    if (full) {
      target = join(logs, "transcript.jsonl");
      try { info = statSync(target, { bigint: true }); } catch {}
    }
  }
  if (!info) return null;
  let receiptInfo;
  try { receiptInfo = lstatSync(join(brainDir, WAKE_RECEIPTS), { bigint: true, throwIfNoEntry: false }); } catch {}
  const fileMeta = fileStatKey(info);
  const receiptVersion = wakeVersion(receiptInfo, volatileWakes.get(brainDir));
  return {
    target,
    sourceFull: target === file,
    fileMeta,
    receiptVersion,
    key: [target, fileMeta, receiptVersion].join(":"),
    size: Number(info.size),
    mtimeMs: Number(info.mtimeMs),
    settled: Math.max(Number(info.mtimeMs), Number(info.ctimeMs)) <= Date.now() - RACY_SEC_MS,
  };
}

// A derived cache may only outlive a parse whose prefix has been fully verified.
const verifiedSnapshots = new WeakMap();

function markVerifiedSnapshot(transcript, target, meta, unverifiedAppends) {
  if (!unverifiedAppends) {
    verifiedSnapshots.set(transcript, { target, fileMeta: meta.fileMeta, receiptVersion: meta.receiptVersion });
  }
  return transcript;
}

function verifiedTranscriptVersion(transcript, version) {
  const source = verifiedSnapshots.get(transcript);
  return !!version?.settled && !!source && source.target === version.target &&
    source.fileMeta === version.fileMeta && source.receiptVersion === version.receiptVersion &&
    transcript.compact !== version.sourceFull;
}

const transcriptCursors = new WeakMap();

function hasCachedTranscript(target) {
  return !!target && transcriptCache.has(target);
}

function attachTranscriptCursor(transcript, target, entry, hasWakeReceipts) {
  if (!transcript || !entry || !target) return transcript;
  transcriptCursors.set(transcript, {
    target,
    brainDir: entry.brainDir,
    compact: !!transcript.compact,
    dev: entry.dev,
    ino: entry.ino,
    fileMeta: entry.fileMeta,
    metaStable: entry.metaStable,
    receiptVersion: entry.receiptVersion,
    byteLength: entry.byteLength,
    parsedOffset: entry.parsedOffset,
    hash: entry.hash,
    hasher: entry.hasher,
    headHash: entry.headHash,
    tailAnchor: entry.tailAnchor,
    anchorState: entry.anchorState || null,
    rawCheckpoints: entry.rawCheckpoints || null,
    unverifiedAppends: entry.unverifiedAppends,
    verifiedAt: entry.verifiedAt,
    committedBranch: entry.committedBranch,
    committedNativeRevision: entry.committedNativeRevision,
    hasCommittedTail: !!(entry.committedTail?.length),
    hasCommittedRestored: !!(entry.committedRestored?.length),
    branch: entry.branch,
    baseRevision: entry.baseRevision,
    baseUpdates: entry.baseUpdates,
    baseGeneration: entry.baseGeneration,
    baseUpdateVersion: entry.baseUpdateVersion,
    hasWakeReceipts: !!hasWakeReceipts,
    committedStepsRef: new WeakRef(entry.committedSteps),
    baseStepsRef: new WeakRef(entry.baseSteps),
  });
  return transcript;
}

function getTranscriptRawCheckpoints(transcript) {
  const src = transcriptCursors.get(transcript);
  if (!src || !Array.isArray(src.rawCheckpoints) || src.rawCheckpoints.length < 2) return null;
  if (src.hasWakeReceipts || src.hasCommittedTail || src.hasCommittedRestored || src.branch) return null;
  return {
    target: src.target,
    brainDir: src.brainDir,
    dev: src.dev,
    ino: src.ino,
    fileMeta: src.fileMeta,
    metaStable: !!src.metaStable,
    receiptVersion: src.receiptVersion,
    byteLength: src.byteLength,
    hash: src.hash,
    blocks: src.rawCheckpoints,
  };
}

function trailingMutatedCommitted(committed, out) {
  if (out === committed) return false;
  if (out.length < committed.length) return true;
  for (let i = 0; i < committed.length; i++) if (out[i] !== committed[i]) return true;
  return false;
}

function captureTranscriptCursor(transcript, maxWindowSteps = 32, maxWindowBytes = 256 * 1024) {
  const src = transcriptCursors.get(transcript);
  if (!src || src.hasCommittedTail || src.hasCommittedRestored) return null;
  const committed = src.committedStepsRef.deref();
  const baseSteps = src.baseStepsRef.deref();
  if (!committed || !baseSteps) return null;
  if (trailingMutatedCommitted(committed, baseSteps)) return null;
  let start = committed.length;
  let winBytes = 0;
  while (start > 0 && committed.length - start < maxWindowSteps) {
    const step = committed[start - 1];
    if (!step || typeof step !== "object" || !Number.isInteger(step.step_index)) break;
    const w = stepWeight(step);
    if (winBytes + w > maxWindowBytes) break;
    winBytes += w;
    start--;
  }
  while (start > 0 && !Number.isInteger(committed[start - 1]?.step_index)) {
    const step = committed[start - 1];
    const w = stepWeight(step);
    if (maxWindowSteps <= 0 || (maxWindowBytes > 0 && winBytes + w > maxWindowBytes)) return null;
    winBytes += w;
    start--;
  }
  if (start > 0 && start < committed.length) {
    const baseIdx = committed[start - 1].step_index;
    for (let i = start; i < committed.length; i++) {
      if (Number.isInteger(committed[i]?.step_index) && !(baseIdx < committed[i].step_index)) return null;
    }
  }
  const windowBaseStepIndex = start > 0 ? committed[start - 1].step_index : -Infinity;
  const windowSteps = committed.slice(start);
  const trailingSteps = baseSteps !== committed ? baseSteps.slice(committed.length) : [];
  return {
    target: src.target,
    brainDir: src.brainDir,
    compact: src.compact,
    dev: src.dev,
    ino: src.ino,
    fileMeta: src.fileMeta,
    metaStable: src.metaStable,
    receiptVersion: src.receiptVersion,
    byteLength: src.byteLength,
    parsedOffset: src.parsedOffset,
    hash: src.hash,
    hasher: src.hasher ? src.hasher.copy() : null,
    headHash: src.headHash,
    tailAnchor: src.tailAnchor ? Buffer.from(src.tailAnchor) : Buffer.alloc(0),
    anchorState: cloneAnchorState(src.anchorState),
    unverifiedAppends: src.unverifiedAppends,
    verifiedAt: src.verifiedAt,
    committedBranch: src.committedBranch,
    committedNativeRevision: src.committedNativeRevision,
    hasCommittedTail: false,
    hasCommittedRestored: false,
    branch: src.branch,
    baseRevision: src.baseRevision,
    baseUpdates: src.baseUpdates ? { ...src.baseUpdates } : {},
    baseGeneration: src.baseGeneration,
    baseUpdateVersion: src.baseUpdateVersion,
    hasWakeReceipts: src.hasWakeReceipts,
    windowStartIndex: start,
    windowBaseStepIndex,
    windowSteps,
    trailingSteps,
    totalCommittedSteps: committed.length,
  };
}

function parseDeltaLinesSync(buf, start, end, out, state, windowBaseStepIndex, committedBranch) {
  for (let p = start; p < end;) {
    const nl = buf.indexOf(10, p);
    const lineEnd = nl >= 0 && nl < end ? nl : end;
    const trimmed = buf.subarray(p, lineEnd).toString("utf8").trim();
    p = nl >= 0 && nl < end ? nl + 1 : end;
    if (!trimmed) continue;
    let parsedStep;
    try { parsedStep = JSON.parse(trimmed); } catch { continue; }
    const index = parsedStep?.step_index;
    if (!Number.isInteger(index) || index <= windowBaseStepIndex) return false;
    applyTranscriptLine(trimmed, out, state);
    if (state.branch !== committedBranch || state.tail || state.restored) return false;
  }
  return true;
}

async function parseDeltaLinesAsync(buf, start, end, out, state, windowBaseStepIndex, committedBranch, ctrl) {
  let t0 = Date.now(), n = 0;
  for (let p = start; p < end;) {
    const nl = buf.indexOf(10, p);
    const lineEnd = nl >= 0 && nl < end ? nl : end;
    const lineLen = lineEnd - p;
    const trimmed = buf.subarray(p, lineEnd).toString("utf8").trim();
    p = nl >= 0 && nl < end ? nl + 1 : end;
    if (trimmed) {
      let parsedStep;
      try { parsedStep = JSON.parse(trimmed); } catch { parsedStep = undefined; }
      if (parsedStep !== undefined) {
        const index = parsedStep?.step_index;
        if (!Number.isInteger(index) || index <= windowBaseStepIndex) return false;
        applyTranscriptLine(trimmed, out, state);
        if (state.branch !== committedBranch || state.tail || state.restored) return false;
      }
    }
    if (((++n & 7) === 0 || lineLen >= 32768) && (ctrl?.signal?.aborted || Date.now() - t0 >= YIELD_SLICE_MS || (ctrl?.prio === 0 && activeHighWork > 0))) {
      await yieldCooperative(ctrl);
      t0 = Date.now();
    }
  }
  return true;
}

function finalizeDeltaResult(cursor, info, fileMeta, pastRacyTick, receiptVersion, size, deltaRes, hasher, added, anchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact) {
  const target = cursor.target;
  const hash = hasher.copy().digest("hex");
  const revision = remembered?.branch === deltaRes.branch && remembered.nativeRevision === deltaRes.nativeRevision
    ? remembered.revision : deltaRes.nativeRevision;
  if (cursor.windowStartIndex > 0) {
    lastContentReadVersions.set(target, Math.max(lastContentReadVersions.get(target) || 0, readSeq));
  }
  if ((deltaRes.updates && deltaRes.updates.length > 0) || deltaRes.branch !== cursor.branch) {
    clearCheckpointIndexes(target);
  }
  if (unverifiedAppends === 0) {
    recordTargetVerified(target, info, fileMeta, size, hash, verifiedAt, pastRacyTick);
  }
  const revisionInfo = recordTranscriptRev(target, size, hash, deltaRes, revision, remembered, readSeq, true);
  const nextCursor = {
    ...cursor,
    compact,
    fileMeta,
    metaStable: pastRacyTick,
    receiptVersion,
    byteLength: size,
    parsedOffset: cursor.parsedOffset + deltaRes.completeLen,
    hash,
    hasher,
    tailAnchor: extendTailAnchor(cursor.tailAnchor, added),
    anchorState,
    unverifiedAppends,
    verifiedAt,
    committedBranch: deltaRes.committedBranch,
    committedNativeRevision: deltaRes.committedNativeRevision,
    branch: deltaRes.branch,
    baseRevision: revision,
    baseUpdates: revisionInfo.updates,
    baseGeneration: revisionInfo.generation,
    baseUpdateVersion: revisionInfo.updateVersion,
    windowSteps: deltaRes.committedWindow,
    trailingSteps: deltaRes.out === deltaRes.committedWindow ? [] : deltaRes.out.slice(deltaRes.committedWindow.length),
    totalCommittedSteps: cursor.windowStartIndex + deltaRes.committedWindow.length,
  };
  return {
    kind: "delta",
    cursor: nextCursor,
    allWindowSteps: deltaRes.out,
    branch: deltaRes.branch,
    revision,
    compact,
    updates: revisionInfo.updates,
    generation: revisionInfo.generation,
    updateVersion: revisionInfo.updateVersion,
    verified: unverifiedAppends === 0,
  };
}

function readTranscriptDeltaSync(brainDir, full, cursor, opts = {}) {
  if (!cursor || cursor.hasCommittedTail || cursor.hasCommittedRestored) return { kind: "fallback" };
  const minBytes = resolveSampledMinBytes(opts);
  const readSeq = ++transcriptReadSerial;
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  let target = file, info;
  try {
    info = statSync(target, { bigint: true });
  } catch {
    if (full) {
      target = join(logs, "transcript.jsonl");
      try { info = statSync(target, { bigint: true }); } catch {}
    }
  }
  if (!info || target !== cursor.target) return { kind: "fallback" };
  const compact = !!(full && target !== file);
  const receiptFile = join(brainDir, WAKE_RECEIPTS);
  let receiptInfo;
  try { receiptInfo = lstatSync(receiptFile, { bigint: true, throwIfNoEntry: false }); } catch {}
  const volatile = volatileWakes.get(brainDir);
  const receiptVersion = wakeVersion(receiptInfo, volatile);
  if (receiptVersion !== cursor.receiptVersion) return { kind: "fallback" };
  const size = Number(info.size);
  const fileMeta = fileStatKey(info);
  const nowMs = Date.now();
  const coarseFs = info.mtimeNs % 1000000000n === 0n && info.ctimeNs % 1000000000n === 0n;
  const ageMs = nowMs - Math.max(Number(info.mtimeMs), Number(info.ctimeMs));
  const pastRacyTick = ageMs >= (coarseFs ? RACY_SEC_MS : RACY_SUBSEC_MS);
  if (hasTargetVerifyHashConflict(target, cursor, info, fileMeta)) return { kind: "fallback" };
  const sameMeta = cursor.fileMeta === fileMeta;
  const sharedSame = size === cursor.byteLength ? inheritTargetVerification(target, cursor, info, fileMeta) : null;
  const tc = transcriptCache.get(target);
  const effUnverifiedSame = sharedSame ? 0 : (tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc.unverifiedAppends) : cursor.unverifiedAppends);
  const effVerifiedAtSame = Math.max(cursor.verifiedAt || 0, sharedSame?.verifiedAt || 0, tc && tc.fileMeta === fileMeta && tc.hash === cursor.hash ? (tc.verifiedAt || 0) : 0);
  const needDeferredVerify = effUnverifiedSame > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS;
  const stableNow = (sameMeta && cursor.metaStable) || !!(sharedSame && sharedSame.metaStable) || !!(tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash);
  if ((sameMeta || sharedSame) && size === cursor.byteLength && stableNow && !needDeferredVerify) {
    touchTranscriptRevision(target);
    const changed = !cursor.metaStable || !sameMeta || cursor.unverifiedAppends !== effUnverifiedSame || cursor.verifiedAt !== effVerifiedAtSame;
    const nextCursor = changed ? { ...cursor, fileMeta, metaStable: true, unverifiedAppends: effUnverifiedSame, verifiedAt: effVerifiedAtSame } : cursor;
    return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
  }
  if (cursor.dev !== info.dev || cursor.ino !== info.ino || size < cursor.byteLength) {
    clearTargetVerifyState(target);
    clearCheckpointIndexes(target);
    clearExtOutputSizeCache(brainDir);
    return { kind: "fallback" };
  }
  if (size > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
  const remembered = transcriptRevisions.get(target);
  remembered && (transcriptRevisions.delete(target), transcriptRevisions.set(target, remembered));
  let fd;
  try {
    fd = openSync(target, "r");
    if (size === cursor.byteLength) {
      const useSampled = cursor.byteLength > minBytes && fileMeta === cursor.fileMeta && cursor.anchorState && cursor.hasher;
      if (useSampled) {
        if (verifySampledAnchorsSync(fd, size, cursor)) {
          recordTargetVerified(target, info, fileMeta, size, cursor.hash, nowMs, pastRacyTick);
          return {
            kind: "unchanged",
            cursor: { ...cursor, fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs },
            verified: true,
          };
        }
      } else {
        const { hasher, hash, bytesRead } = hashPrefix(fd, size);
        if (bytesRead === size && hash === cursor.hash) {
          recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
          return {
            kind: "unchanged",
            cursor: { ...cursor, fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs, hasher },
            verified: true,
          };
        }
      }
      deleteTranscriptCache(target);
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    const sharedPrefix = inheritTargetVerification(target, cursor, info, cursor.fileMeta);
    const curUnverified = sharedPrefix ? 0 : cursor.unverifiedAppends;
    const curVerifiedAt = sharedPrefix ? Math.max(cursor.verifiedAt || 0, sharedPrefix.verifiedAt) : cursor.verifiedAt;
    const isLarge = cursor.byteLength > minBytes && !!cursor.anchorState && !!cursor.hasher;
    const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
    const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
    const anchorStart = cursor.byteLength - cursor.tailAnchor.length;
    const headLen = Math.min(TAIL_ANCHOR_BYTES, cursor.byteLength);
    const headIntact = pastRacyTick || (!!cursor.headHash && bufferSampleHash(readRange(fd, 0, headLen)) === cursor.headHash);
    const fastAppend = headIntact && cursor.byteLength > FULL_PREFIX_VERIFY_BYTES && cursor.parsedOffset >= anchorStart &&
      cursor.hasher && curUnverified < verifyEveryAppends && nowMs - curVerifiedAt < verifyEveryMs;
    let delta, added, hasher, unverifiedAppends = 0, verifiedAt = nowMs;
    if (fastAppend) {
      const len = size - anchorStart;
      const chunk = readRange(fd, anchorStart, len);
      if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor)) {
        delta = chunk.subarray(cursor.parsedOffset - anchorStart);
        added = chunk.subarray(cursor.tailAnchor.length);
        hasher = cursor.hasher.copy().update(added);
        unverifiedAppends = curUnverified + 1;
        verifiedAt = curVerifiedAt;
      }
    } else if (isLarge && headIntact && cursor.parsedOffset >= anchorStart) {
      const len = size - anchorStart;
      const chunk = readRange(fd, anchorStart, len);
      if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor) &&
          verifySampledAnchorsSync(fd, cursor.byteLength, cursor, { skipTail: true, skipHead: !pastRacyTick })) {
        delta = chunk.subarray(cursor.parsedOffset - anchorStart);
        added = chunk.subarray(cursor.tailAnchor.length);
        hasher = cursor.hasher.copy().update(added);
      }
    } else if (!isLarge) {
      const prefix = hashPrefix(fd, cursor.byteLength);
      if (prefix.bytesRead === cursor.byteLength && prefix.hash === cursor.hash) {
        const len = size - cursor.parsedOffset;
        const chunk = readRange(fd, cursor.parsedOffset, len);
        if (chunk.length === len) {
          delta = chunk;
          added = chunk.subarray(cursor.byteLength - cursor.parsedOffset);
          hasher = prefix.hasher.update(added);
        }
      }
    }
    if (!delta) {
      deleteTranscriptCache(target);
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    const lastNl = delta.lastIndexOf(10);
    const completeLen = lastNl >= 0 ? lastNl + 1 : 0;
    const committedWindow = cursor.windowSteps.slice();
    const committedState = { branch: cursor.committedBranch, revision: cursor.committedNativeRevision, tail: undefined, restored: undefined };
    if (completeLen > 0 && !parseDeltaLinesSync(delta, 0, completeLen, committedWindow, committedState, cursor.windowBaseStepIndex, cursor.committedBranch)) {
      clearCheckpointIndexes(target);
      return { kind: "fallback" };
    }
    let out = committedWindow;
    let endState = committedState;
    if (completeLen < delta.length) {
      out = committedWindow.slice();
      endState = { ...committedState, updates: committedState.updates ? committedState.updates.slice() : undefined };
      if (!parseDeltaLinesSync(delta, completeLen, delta.length, out, endState, cursor.windowBaseStepIndex, cursor.committedBranch)) {
        clearCheckpointIndexes(target);
        return { kind: "fallback" };
      }
      if (trailingMutatedCommitted(committedWindow, out)) {
        clearCheckpointIndexes(target);
        return { kind: "fallback" };
      }
    }
    const nextAnchorState = feedAnchorState(cloneAnchorState(cursor.anchorState) || createAnchorState(minBytes), added, cursor.byteLength);
    return finalizeDeltaResult(cursor, info, fileMeta, pastRacyTick, receiptVersion, size, {
      out,
      committedWindow,
      branch: endState.branch,
      nativeRevision: endState.revision,
      committedBranch: committedState.branch,
      committedNativeRevision: committedState.revision,
      updates: endState.updates || [],
      safeUpdates: endState.safeUpdates,
      completeLen,
    }, hasher, added, nextAnchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact);
  } catch {
    return { kind: "fallback" };
  } finally {
    fd !== undefined && closeSync(fd);
  }
}

async function readTranscriptDeltaAsync(brainDir, full, cursor, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  if (!cursor || cursor.hasCommittedTail || cursor.hasCommittedRestored) return { kind: "fallback" };
  const minBytes = resolveSampledMinBytes(opts);
  const readSeq = ++transcriptReadSerial;
  const reqPrio = normalizePriority(opts?.priority ?? "normal");
  const effPrio = Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const endHigh = effPrio >= 2 ? beginHighWork() : null;
  try {
    const logs = join(brainDir, ".system_generated", "logs");
    const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
    let target = file, info;
    try { info = await statAsync(target, { bigint: true }); } catch {
      if (full) {
        target = join(logs, "transcript.jsonl");
        try { info = await statAsync(target, { bigint: true }); } catch {}
      }
    }
    if (reqSignal?.aborted) throw abortErr(reqSignal);
    if (!info || target !== cursor.target) return { kind: "fallback" };
    const compact = !!(full && target !== file);
    const receiptFile = join(brainDir, WAKE_RECEIPTS);
    const receiptInfo = await transcriptReceiptInfo(receiptFile);
    if (reqSignal?.aborted) throw abortErr(reqSignal);
    const volatile = volatileWakes.get(brainDir);
    const receiptVersion = wakeVersion(receiptInfo, volatile);
    if (receiptVersion !== cursor.receiptVersion) return { kind: "fallback" };
    const size = Number(info.size);
    const fileMeta = fileStatKey(info);
    const nowMs = Date.now();
    const coarseFs = info.mtimeNs % 1000000000n === 0n && info.ctimeNs % 1000000000n === 0n;
    const ageMs = nowMs - Math.max(Number(info.mtimeMs), Number(info.ctimeMs));
    const pastRacyTick = ageMs >= (coarseFs ? RACY_SEC_MS : RACY_SUBSEC_MS);
    if (hasTargetVerifyHashConflict(target, cursor, info, fileMeta)) return { kind: "fallback" };
    const sameMeta = cursor.fileMeta === fileMeta;
    const sharedSame = size === cursor.byteLength ? inheritTargetVerification(target, cursor, info, fileMeta) : null;
    const tc = transcriptCache.get(target);
    const effUnverifiedSame = sharedSame ? 0 : (tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc.unverifiedAppends) : cursor.unverifiedAppends);
    const effVerifiedAtSame = Math.max(cursor.verifiedAt || 0, sharedSame?.verifiedAt || 0, tc && tc.fileMeta === fileMeta && tc.hash === cursor.hash ? (tc.verifiedAt || 0) : 0);
    const needDeferredVerify = effUnverifiedSame > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS;
    const stableNow = (sameMeta && cursor.metaStable) || !!(sharedSame && sharedSame.metaStable) || !!(tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash);
    if ((sameMeta || sharedSame) && size === cursor.byteLength && stableNow && !needDeferredVerify) {
      touchTranscriptRevision(target);
      const changed = !cursor.metaStable || !sameMeta || cursor.unverifiedAppends !== effUnverifiedSame || cursor.verifiedAt !== effVerifiedAtSame;
      const nextCursor = changed ? { ...cursor, fileMeta, metaStable: true, unverifiedAppends: effUnverifiedSame, verifiedAt: effVerifiedAtSame } : cursor;
      return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
    }
    if (cursor.dev !== info.dev || cursor.ino !== info.ino || size < cursor.byteLength) {
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    if (size > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
    const isHuge = willBeHugeRead(info, fileMeta, cursor, minBytes);
    const ctrl = makeWorkCtrl(effPrio, reqSignal, opts?._parentCtrl);
    try {
      return await withTranscriptReadSlot(ctrl, async (waited) => {
        let curInfo = info, curReceipt = receiptInfo;
        if (waited) {
          try { curInfo = await statAsync(target, { bigint: true }); } catch { return { kind: "fallback" }; }
          curReceipt = await transcriptReceiptInfo(receiptFile);
          if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
          if (wakeVersion(curReceipt, volatileWakes.get(brainDir)) !== cursor.receiptVersion) return { kind: "fallback" };
        }
        const curSize = Number(curInfo.size);
        const curFileMeta = fileStatKey(curInfo);
        const curNowMs = Date.now();
        const curCoarse = curInfo.mtimeNs % 1000000000n === 0n && curInfo.ctimeNs % 1000000000n === 0n;
        const curAgeMs = curNowMs - Math.max(Number(curInfo.mtimeMs), Number(curInfo.ctimeMs));
        const curPastRacy = curAgeMs >= (curCoarse ? RACY_SEC_MS : RACY_SUBSEC_MS);
        if (hasTargetVerifyHashConflict(target, cursor, curInfo, curFileMeta)) return { kind: "fallback" };
        const curSameMeta = cursor.fileMeta === curFileMeta;
        const sharedSame2 = curSize === cursor.byteLength ? inheritTargetVerification(target, cursor, curInfo, curFileMeta) : null;
        const tc2 = transcriptCache.get(target);
        const curEffUnverified = sharedSame2 ? 0 : (tc2 && tc2.fileMeta === curFileMeta && tc2.metaStable && tc2.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc2.unverifiedAppends) : cursor.unverifiedAppends);
        const curEffVerifiedAt = Math.max(cursor.verifiedAt || 0, sharedSame2?.verifiedAt || 0, tc2 && tc2.fileMeta === curFileMeta && tc2.hash === cursor.hash ? (tc2.verifiedAt || 0) : 0);
        const curNeedVerify = curEffUnverified > 0 && curAgeMs >= DEFERRED_VERIFY_IDLE_MS;
        const curStable = (curSameMeta && cursor.metaStable) || !!(sharedSame2 && sharedSame2.metaStable) || !!(tc2 && tc2.fileMeta === curFileMeta && tc2.metaStable && tc2.hash === cursor.hash);
        if ((curSameMeta || sharedSame2) && curSize === cursor.byteLength && curStable && !curNeedVerify) {
          touchTranscriptRevision(target);
          const changed = !cursor.metaStable || !curSameMeta || cursor.unverifiedAppends !== curEffUnverified || cursor.verifiedAt !== curEffVerifiedAt;
          const nextCursor = changed ? { ...cursor, fileMeta: curFileMeta, metaStable: true, unverifiedAppends: curEffUnverified, verifiedAt: curEffVerifiedAt } : cursor;
          return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
        }
        if (cursor.dev !== curInfo.dev || cursor.ino !== curInfo.ino || curSize < cursor.byteLength) {
          clearTargetVerifyState(target);
          clearCheckpointIndexes(target);
          clearExtOutputSizeCache(brainDir);
          return { kind: "fallback" };
        }
        if (curSize > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
        const remembered = transcriptRevisions.get(target);
        remembered && (transcriptRevisions.delete(target), transcriptRevisions.set(target, remembered));
        const handle = await openAsync(target, "r");
        try {
          if (curSize === cursor.byteLength) {
            const useSampled = cursor.byteLength > minBytes && curFileMeta === cursor.fileMeta && cursor.anchorState && cursor.hasher;
            if (useSampled) {
              if (await verifySampledAnchorsAsync(handle, curSize, cursor, ctrl)) {
                recordTargetVerified(target, curInfo, curFileMeta, curSize, cursor.hash, curNowMs, curPastRacy);
                return {
                  kind: "unchanged",
                  cursor: { ...cursor, fileMeta: curFileMeta, metaStable: curPastRacy, unverifiedAppends: 0, verifiedAt: curNowMs },
                  verified: true,
                };
              }
            } else {
              const { hasher, hash, bytesRead } = await hashPrefixAsync(handle, curSize, ctrl);
              if (bytesRead === curSize && hash === cursor.hash) {
                recordTargetVerified(target, curInfo, curFileMeta, curSize, hash, curNowMs, curPastRacy);
                return {
                  kind: "unchanged",
                  cursor: { ...cursor, fileMeta: curFileMeta, metaStable: curPastRacy, unverifiedAppends: 0, verifiedAt: curNowMs, hasher },
                  verified: true,
                };
              }
            }
            deleteTranscriptCache(target);
            clearTargetVerifyState(target);
            clearCheckpointIndexes(target);
            clearExtOutputSizeCache(brainDir);
            return { kind: "fallback" };
          }
          const sharedPrefix = inheritTargetVerification(target, cursor, curInfo, cursor.fileMeta);
          const curUnverified = sharedPrefix ? 0 : cursor.unverifiedAppends;
          const curVerifiedAt = sharedPrefix ? Math.max(cursor.verifiedAt || 0, sharedPrefix.verifiedAt) : cursor.verifiedAt;
          const isLarge = cursor.byteLength > minBytes && !!cursor.anchorState && !!cursor.hasher;
          const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
          const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
          const anchorStart = cursor.byteLength - cursor.tailAnchor.length;
          const headLen = Math.min(TAIL_ANCHOR_BYTES, cursor.byteLength);
          const headIntact = curPastRacy || (!!cursor.headHash && bufferSampleHash(await readRangeAsync(handle, 0, headLen, ctrl)) === cursor.headHash);
          const fastAppend = headIntact && cursor.byteLength > FULL_PREFIX_VERIFY_BYTES && cursor.parsedOffset >= anchorStart &&
            cursor.hasher && curUnverified < verifyEveryAppends && curNowMs - curVerifiedAt < verifyEveryMs;
          let delta, added, hasher, unverifiedAppends = 0, verifiedAt = curNowMs;
          if (fastAppend) {
            const len = curSize - anchorStart;
            const chunk = await readRangeAsync(handle, anchorStart, len, ctrl);
            if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor)) {
              delta = chunk.subarray(cursor.parsedOffset - anchorStart);
              added = chunk.subarray(cursor.tailAnchor.length);
              hasher = cursor.hasher.copy().update(added);
              unverifiedAppends = curUnverified + 1;
              verifiedAt = curVerifiedAt;
            }
          } else if (isLarge && headIntact && cursor.parsedOffset >= anchorStart) {
            const len = curSize - anchorStart;
            const chunk = await readRangeAsync(handle, anchorStart, len, ctrl);
            if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor) &&
                await verifySampledAnchorsAsync(handle, cursor.byteLength, cursor, ctrl, { skipTail: true, skipHead: !curPastRacy })) {
              delta = chunk.subarray(cursor.parsedOffset - anchorStart);
              added = chunk.subarray(cursor.tailAnchor.length);
              hasher = cursor.hasher.copy().update(added);
            }
          } else if (!isLarge) {
            const prefix = await hashPrefixAsync(handle, cursor.byteLength, ctrl);
            if (prefix.bytesRead === cursor.byteLength && prefix.hash === cursor.hash) {
              const len = curSize - cursor.parsedOffset;
              const chunk = await readRangeAsync(handle, cursor.parsedOffset, len, ctrl);
              if (chunk.length === len) {
                delta = chunk;
                added = chunk.subarray(cursor.byteLength - cursor.parsedOffset);
                hasher = prefix.hasher.update(added);
              }
            }
          }
          if (!delta) {
            deleteTranscriptCache(target);
            clearTargetVerifyState(target);
            clearCheckpointIndexes(target);
            clearExtOutputSizeCache(brainDir);
            return { kind: "fallback" };
          }
          const lastNl = delta.lastIndexOf(10);
          const completeLen = lastNl >= 0 ? lastNl + 1 : 0;
          const committedWindow = cursor.windowSteps.slice();
          const committedState = { branch: cursor.committedBranch, revision: cursor.committedNativeRevision, tail: undefined, restored: undefined };
          if (completeLen > 0 && !(await parseDeltaLinesAsync(delta, 0, completeLen, committedWindow, committedState, cursor.windowBaseStepIndex, cursor.committedBranch, ctrl))) {
            clearCheckpointIndexes(target);
            return { kind: "fallback" };
          }
          let out = committedWindow;
          let endState = committedState;
          if (completeLen < delta.length) {
            out = committedWindow.slice();
            endState = { ...committedState, updates: committedState.updates ? committedState.updates.slice() : undefined };
            if (!(await parseDeltaLinesAsync(delta, completeLen, delta.length, out, endState, cursor.windowBaseStepIndex, cursor.committedBranch, ctrl))) {
              clearCheckpointIndexes(target);
              return { kind: "fallback" };
            }
            if (trailingMutatedCommitted(committedWindow, out)) {
              clearCheckpointIndexes(target);
              return { kind: "fallback" };
            }
          }
          const nextAnchorState = feedAnchorState(cloneAnchorState(cursor.anchorState) || createAnchorState(minBytes), added, cursor.byteLength);
          return finalizeDeltaResult(cursor, curInfo, curFileMeta, curPastRacy, receiptVersion, curSize, {
            out,
            committedWindow,
            branch: endState.branch,
            nativeRevision: endState.revision,
            committedBranch: committedState.branch,
            committedNativeRevision: committedState.revision,
            updates: endState.updates || [],
            safeUpdates: endState.safeUpdates,
            completeLen,
          }, hasher, added, nextAnchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact);
        } finally {
          await handle.close();
        }
      }, isHuge);
    } finally {
      ctrl.cleanup?.();
    }
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return { kind: "fallback" };
  } finally {
    endHigh?.();
  }
}

function touchTranscriptRevision(target,restore){if(!target)return null;let entry=transcriptRevisions.get(target);if(!entry&&restore?.target===target&&(entry=restore.entry),!entry)return null;for(transcriptRevisions.delete(target),transcriptRevisions.set(target,entry);transcriptRevisions.size>MAX_TRANSCRIPT_REVISIONS;)transcriptRevisions.delete(transcriptRevisions.keys().next().value);return{target,entry}}function readTranscriptSteps(brainDir,full=!1){return readTranscript(brainDir,full).steps}const missingTranscriptVersions=new Map,lastContentReadVersions=new Map;function missingTranscript(target,readSeq){const lastContent=lastContentReadVersions.get(target)||0,cached=missingTranscriptVersions.get(target);if(cached&&cached.updateVersion>=lastContent)return{steps:[],branch:"",revision:"",compact:!1,updates:{},generation:cached.generation,updateVersion:cached.updateVersion};readSeq>=lastContent&&(deleteTranscriptCache(target),transcriptRevisions.delete(target),clearTargetVerifyState(target),clearCheckpointIndexes(target));const entry={generation:lastContent?String(readSeq):"",updateVersion:readSeq};return readSeq>=lastContent&&missingTranscriptVersions.set(target,entry),{steps:[],branch:"",revision:"",compact:!1,updates:{},generation:entry.generation,updateVersion:entry.updateVersion}}function transcriptMeta(brainDir,target,info,receiptInfo,readSeq){const size=Number(info.size),volatile=volatileWakes.get(brainDir),fileMeta=fileStatKey(info),receiptVersion=wakeVersion(receiptInfo,volatile),nowMs=Date.now(),coarseFs=info.mtimeNs%1000000000n===0n&&info.ctimeNs%1000000000n===0n,ageMs=nowMs-Math.max(Number(info.mtimeMs),Number(info.ctimeMs)),pastRacyTick=ageMs>=(coarseFs?RACY_SEC_MS:RACY_SUBSEC_MS),remembered=transcriptRevisions.get(target);remembered&&(transcriptRevisions.delete(target),transcriptRevisions.set(target,remembered));const cached=transcriptCache.get(target),needDeferredVerify=!!(cached&&cached.unverifiedAppends>0&&ageMs>=DEFERRED_VERIFY_IDLE_MS);return{size,volatile,fileMeta,receiptVersion,nowMs,ageMs,pastRacyTick,remembered,cached,needDeferredVerify,readSeq}}function recordTranscriptRev(target,byteLength,hash,parsed,revision,previous,readSeq,incremental){if(parsed.out.length)lastContentReadVersions.set(target,Math.max(lastContentReadVersions.get(target)||0,readSeq));const continuing=previous&&previous.branch===parsed.branch,same=continuing&&previous.nativeRevision===parsed.nativeRevision&&previous.revision===revision;let updateVersion=same?previous.updateVersion||0:readSeq,updates={},generation="";if(same){updates=previous.updates||{};generation=previous.generation||""}else{const stable=incremental&&parsed.safeUpdates!==!1;if(stable){continuing&&Object.assign(updates,previous.updates||{});for(const seq of parsed.updates||[])updates[seq]=updateVersion}generation=stable?continuing?previous.generation||"":"":revision}const entry={byteLength,hash,branch:parsed.branch,nativeRevision:parsed.nativeRevision,revision,updates,updateVersion,generation,readSeq},current=transcriptRevisions.get(target);if(!current||current===previous||(current.updateVersion||0)<updateVersion||((current.updateVersion||0)===updateVersion&&(current.readSeq||0)<=readSeq)){for(transcriptRevisions.set(target,entry);transcriptRevisions.size>MAX_TRANSCRIPT_REVISIONS;)transcriptRevisions.delete(transcriptRevisions.keys().next().value)}return{updates,generation,updateVersion}}function makeTranscriptEntry(brainDir,cold,info,meta,byteLength,parsedOffset,parsed,hash,hasher,headHash,tailAnchor,anchorState,unverifiedAppends,verifiedAt,revision,updates,generation,updateVersion,transcript){return{brainDir,cold,dev:info.dev,ino:info.ino,fileMeta:meta.fileMeta,metaStable:meta.pastRacyTick,receiptVersion:meta.receiptVersion,byteLength,parsedOffset,weight:transcriptEntryWeight(byteLength,parsed.out,parsed.committedSteps,parsed.committedTail,parsed.committedRestored,transcript.steps,tailAnchor),hash,hasher,headHash,tailAnchor,anchorState:anchorState||null,rawCheckpoints:parsed.rawCheckpoints||null,unverifiedAppends,verifiedAt,branch:parsed.branch,baseRevision:revision,baseUpdates:updates,baseGeneration:generation,baseUpdateVersion:updateVersion,baseSteps:parsed.out,committedSteps:parsed.committedSteps,committedBranch:parsed.committedBranch,committedNativeRevision:parsed.committedNativeRevision,committedTail:parsed.committedTail,committedRestored:parsed.committedRestored,transcript}}function readTranscript(brainDir,full=!1,opts={}){const minBytes=resolveSampledMinBytes(opts),readSeq=++transcriptReadSerial,cold=opts?.cold===!0,logs=join(brainDir,".system_generated","logs"),file=join(logs,full?"transcript_full.jsonl":"transcript.jsonl");let target=file,info;try{info=statSync(target,{bigint:!0})}catch{if(full){target=join(logs,"transcript.jsonl");try{info=statSync(target,{bigint:!0})}catch{}}}if(!info)return missingTranscript(file,readSeq);missingTranscriptVersions.delete(file);const compact=!!(full&&target!==file);try{const receiptFile=join(brainDir,WAKE_RECEIPTS);let receiptInfo;try{receiptInfo=lstatSync(receiptFile,{bigint:!0,throwIfNoEntry:!1})}catch{}const m=transcriptMeta(brainDir,target,info,receiptInfo,readSeq),{size,volatile,fileMeta,receiptVersion,nowMs,ageMs,pastRacyTick,remembered,cached}=m,returnCached=entry=>(transcriptCache.delete(target),transcriptCache.set(target,entry),entry.receiptVersion!==receiptVersion&&(entry.receiptVersion=receiptVersion,entry.transcript=buildWakeTranscript(entry.baseSteps,entry.branch,entry.baseRevision,compact,volatile,receiptInfo,receiptFile,entry.baseUpdates,entry.baseGeneration,entry.baseUpdateVersion),updateTranscriptCacheWeight(target,entry)),attachTranscriptCursor(entry.transcript.compact===compact?entry.transcript:{...entry.transcript,compact},target,entry,!!volatile||!!receiptInfo?.isFile()));if(cached&&cached.byteLength===size){const sameMeta=cached.fileMeta===fileMeta,sharedSame=inheritTargetVerification(target,cached,info,fileMeta);if(sharedSame&&(sameMeta||sharedSame.metaStable)&&(cached.unverifiedAppends=0,cached.verifiedAt=Math.max(cached.verifiedAt||0,sharedSame.verifiedAt),cached.fileMeta=fileMeta,cached.metaStable=(sameMeta&&cached.metaStable)||!!sharedSame.metaStable),cached.fileMeta===fileMeta&&cached.metaStable&&!(cached.unverifiedAppends>0&&ageMs>=DEFERRED_VERIFY_IDLE_MS))return returnCached(cached)}if(cached&&cached.dev===info.dev&&cached.ino===info.ino&&cached.byteLength===size){let fd;try{fd=openSync(target,"r");const useSampled=cached.byteLength>minBytes&&fileMeta===cached.fileMeta&&cached.anchorState&&cached.hasher;if(useSampled){if(verifySampledAnchorsSync(fd,size,cached))return cached.fileMeta=fileMeta,cached.metaStable=pastRacyTick,cached.unverifiedAppends=0,cached.verifiedAt=nowMs,recordTargetVerified(target,info,fileMeta,size,cached.hash,nowMs,pastRacyTick),returnCached(cached)}else{const{hasher:hasher2,hash:hash2,bytesRead}=hashPrefix(fd,size);if(bytesRead===size&&hash2===cached.hash)return cached.fileMeta=fileMeta,cached.metaStable=pastRacyTick,cached.unverifiedAppends=0,cached.verifiedAt=nowMs,cached.hasher=hasher2,recordTargetVerified(target,info,fileMeta,size,hash2,nowMs,pastRacyTick),returnCached(cached)}deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target),clearExtOutputSizeCache(brainDir)}finally{fd!==void 0&&closeSync(fd)}}if(cached&&cached.dev===info.dev&&cached.ino===info.ino&&size>cached.byteLength){let fd;try{fd=openSync(target,"r");const sharedPrefix=inheritTargetVerification(target,cached,info,cached.fileMeta),curUnverified=sharedPrefix?0:cached.unverifiedAppends,curVerifiedAt=sharedPrefix?Math.max(cached.verifiedAt||0,sharedPrefix.verifiedAt):cached.verifiedAt,isLarge=cached.byteLength>minBytes&&!!cached.anchorState&&!!cached.hasher,verifyEveryAppends=isLarge?SAMPLED_VERIFY_EVERY_APPENDS:VERIFY_EVERY_APPENDS,verifyEveryMs=isLarge?SAMPLED_VERIFY_EVERY_MS:VERIFY_EVERY_MS,anchorStart=cached.byteLength-cached.tailAnchor.length,headLen=Math.min(TAIL_ANCHOR_BYTES,cached.byteLength),headIntact=pastRacyTick||!!cached.headHash&&bufferSampleHash(readRange(fd,0,headLen))===cached.headHash,fastAppend=headIntact&&cached.byteLength>FULL_PREFIX_VERIFY_BYTES&&cached.parsedOffset>=anchorStart&&cached.hasher&&curUnverified<verifyEveryAppends&&nowMs-curVerifiedAt<verifyEveryMs;let deltaBuf,newBytes,nextHasher,hash2,nextUnverified,nextVerifiedAt;if(fastAppend){const readLen=size-anchorStart,chunk=readRange(fd,anchorStart,readLen);chunk.length===readLen&&chunk.subarray(0,cached.tailAnchor.length).equals(cached.tailAnchor)&&(deltaBuf=chunk.subarray(cached.parsedOffset-anchorStart),newBytes=chunk.subarray(cached.tailAnchor.length),nextHasher=cached.hasher.copy().update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=curUnverified+1,nextVerifiedAt=curVerifiedAt)}else if(isLarge&&headIntact&&cached.parsedOffset>=anchorStart){const readLen=size-anchorStart,chunk=readRange(fd,anchorStart,readLen);chunk.length===readLen&&chunk.subarray(0,cached.tailAnchor.length).equals(cached.tailAnchor)&&verifySampledAnchorsSync(fd,cached.byteLength,cached,{skipTail:!0,skipHead:!pastRacyTick})&&(deltaBuf=chunk.subarray(cached.parsedOffset-anchorStart),newBytes=chunk.subarray(cached.tailAnchor.length),nextHasher=cached.hasher.copy().update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=0,nextVerifiedAt=nowMs)}else if(!isLarge){const{hasher:hasher2,hash:prefixHash,bytesRead}=hashPrefix(fd,cached.byteLength);if(bytesRead===cached.byteLength&&prefixHash===cached.hash){const deltaLen=size-cached.parsedOffset,buf2=readRange(fd,cached.parsedOffset,deltaLen);buf2.length===deltaLen&&(deltaBuf=buf2,newBytes=buf2.subarray(cached.byteLength-cached.parsedOffset),nextHasher=hasher2.update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=0,nextVerifiedAt=nowMs)}}if(deltaBuf){const parsed2=parseTranscriptBuffer(deltaBuf,cached.committedSteps,cached.committedBranch,cached.committedNativeRevision,cached.committedTail,cached.committedRestored);let revision2=parsed2.nativeRevision;remembered&&remembered.branch===parsed2.branch&&parsed2.nativeRevision===remembered.nativeRevision&&(revision2=remembered.revision),(parsed2.updates?.length>0||parsed2.branch!==cached.branch||parsed2.committedTail||parsed2.committedRestored)&&clearCheckpointIndexes(target),nextUnverified===0&&recordTargetVerified(target,info,fileMeta,size,hash2,nextVerifiedAt,pastRacyTick);const revisionInfo2=recordTranscriptRev(target,size,hash2,parsed2,revision2,remembered,m.readSeq,!0);const transcript2=buildWakeTranscript(parsed2.out,parsed2.branch,revision2,compact,volatile,receiptInfo,receiptFile,revisionInfo2.updates,revisionInfo2.generation,revisionInfo2.updateVersion),nextAnchorState=feedAnchorState(cloneAnchorState(cached.anchorState)||createAnchorState(minBytes),newBytes,cached.byteLength);const entry2=makeTranscriptEntry(brainDir,cold,info,m,size,cached.parsedOffset+parsed2.completeLen,parsed2,hash2,nextHasher,cached.headHash,extendTailAnchor(cached.tailAnchor,newBytes),nextAnchorState,nextUnverified,nextVerifiedAt,revision2,revisionInfo2.updates,revisionInfo2.generation,revisionInfo2.updateVersion,transcript2);return storeTranscriptCache(target,entry2),attachTranscriptCursor(transcript2,target,entry2,!!volatile||!!receiptInfo?.isFile())}deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target),clearExtOutputSizeCache(brainDir)}finally{fd!==void 0&&closeSync(fd)}}const buf=readFileSync(target);if(buf.length===0&&cached?.baseSteps?.length>0&&ageMs<RACY_SEC_MS)return returnCached(cached);const parsed=parseTranscriptBuffer(buf),hasher=createHash("sha256").update(buf),hash=hasher.copy().digest("hex"),coldHeadHash=bufferSampleHash(buf,0,Math.min(TAIL_ANCHOR_BYTES,buf.length)),anchorState=feedAnchorState(createAnchorState(minBytes),buf,0);let revision=parsed.nativeRevision,extInvalid=!!cached;remembered&&(remembered.branch===parsed.branch&&buf.length>=remembered.byteLength&&createHash("sha256").update(buf.subarray(0,remembered.byteLength)).digest("hex")===remembered.hash?parsed.nativeRevision===remembered.nativeRevision&&(revision=remembered.revision):(extInvalid=!0,remembered.branch===parsed.branch&&(revision=hash.slice(0,20)))),extInvalid&&(clearExtOutputSizeCache(brainDir),clearCheckpointIndexes(target));const revisionInfo=recordTranscriptRev(target,buf.length,hash,parsed,revision,remembered,m.readSeq,!1);const transcript=buildWakeTranscript(parsed.out,parsed.branch,revision,compact,volatile,receiptInfo,receiptFile,revisionInfo.updates,revisionInfo.generation,revisionInfo.updateVersion),tailAnchor=Buffer.from(buf.subarray(Math.max(0,buf.length-TAIL_ANCHOR_BYTES)));if(buf.length===size&&!(buf.length===0&&lastContentReadVersions.has(target))){recordTargetVerified(target,info,fileMeta,buf.length,hash,nowMs,pastRacyTick);const entry3=makeTranscriptEntry(brainDir,cold,info,m,buf.length,parsed.completeLen,parsed,hash,hasher,coldHeadHash,tailAnchor,anchorState,0,nowMs,revision,revisionInfo.updates,revisionInfo.generation,revisionInfo.updateVersion,transcript);storeTranscriptCache(target,entry3),attachTranscriptCursor(transcript,target,entry3,!!volatile||!!receiptInfo?.isFile())}else cached&&deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target);return transcript}catch{return full?{...readTranscript(brainDir,!1,opts),compact:!0}:missingTranscript(file,readSeq)}}const transcriptFlights=new Map;async function applyWakeReceiptsAsync(steps,links,ctrl){let previous,out=null,t0=Date.now();const applied=[];for(let i=0;i<steps.length;i++){const step=steps[i];if(explicitOwner(step)&&(previous=void 0),!!modelWork(step)){if(previous){const link=wakeLink(previous,step);if(links.has(link)){out||(out=steps.slice());const clone={...step},identity=step[STEP_IDENTITY];identity!==void 0&&Object.defineProperty(clone,STEP_IDENTITY,{value:identity}),Object.defineProperty(clone,OBSERVED_WAKE,{value:!0}),out[i]=clone,applied.push(link)}}previous=completedReply(step)?step:void 0}((i+1)&15)===0&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return out&&Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{steps:out||steps,witness:applied.length?createHash("sha256").update(applied.join(`
`)).digest("hex").slice(0,20):""}}async function hashBufferAsync(buf,ctrl,prefixLen=-1){const hasher=createHash("sha256"),STEP=512*1024;let t0=Date.now(),prefixHash=prefixLen===0?createHash("sha256").digest("hex"):null;for(let p=0;p<buf.length;p+=STEP){const end=Math.min(buf.length,p+STEP);if(prefixHash===null&&prefixLen>p&&prefixLen<=end){hasher.update(buf.subarray(p,prefixLen)),prefixHash=hasher.copy().digest("hex"),prefixLen<end&&hasher.update(buf.subarray(prefixLen,end))}else hasher.update(buf.subarray(p,end));end<buf.length&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return{hasher,prefixHash}}async function readRangeAsync(fh,offset,length,ctrl){if(length<=0)return Buffer.alloc(0);const buf=Buffer.allocUnsafe(length);let done=0;for(;done<length;){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);const{bytesRead:n}=await fh.read(buf,done,length-done,offset+done);if(n<=0)return buf.subarray(0,done);done+=n}return buf}async function hashPrefixAsync(fh,size,ctrl){const hasher=createHash("sha256"),chunk=Buffer.allocUnsafe(Math.min(Math.max(size,1),65536));let pos2=0,t0=Date.now();for(;pos2<size;){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);const{bytesRead:n}=await fh.read(chunk,0,Math.min(chunk.length,size-pos2),pos2);if(n<=0)break;hasher.update(n===chunk.length?chunk:chunk.subarray(0,n)),pos2+=n,pos2<size&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return{hasher,hash:hasher.copy().digest("hex"),bytesRead:pos2}}async function buildWakeTranscriptAsync(baseSteps,branch,baseRevision,compact,volatile,receiptInfo,receiptFile,updates={},generation="",updateVersion=0,ctrl){if(!volatile&&!receiptInfo?.isFile())return{steps:baseSteps,branch,revision:baseRevision,compact,updates,generation,updateVersion};const links=new Set(volatile);if(receiptInfo?.isFile())try{for(const link of(await readFileAsync(receiptFile,"utf8")).split(`
`))link&&links.add(link)}catch{}const{steps,witness}=await applyWakeReceiptsAsync(baseSteps,links,ctrl);return{steps,branch,revision:witness?`${baseRevision}:wake:${witness}`:baseRevision,compact,updates,generation:witness?[generation,`wake:${witness}`].filter(Boolean).join(":"):generation,updateVersion}}

async function readWholeTranscriptStreamAsync(target, remembered, ctrl, minBytes = sampledVerifyMinBytes) {
  const fh = await openAsync(target, "r");
  try {
    const CHUNK = 1024 * 1024;
    const chunkBuf = Buffer.allocUnsafe(CHUNK);
    const hasher = createHash("sha256");
    const rememberedTarget = remembered ? remembered.byteLength : -1;
    let rememberedPrefixHash = rememberedTarget === 0 ? createHash("sha256").digest("hex") : null;
    const headChunks = [];
    let headLen = 0;
    let tailAnchor = Buffer.alloc(0);
    const anchorState = createAnchorState(minBytes);
    const cpTracker = createRawCheckpointTracker();
    const committedSteps = [];
    const committedState = { branch: "", revision: "", tail: undefined, restored: undefined };
    let totalBytes = 0;
    let completeLen = 0;
    let carry = Buffer.alloc(0);
    let t0 = Date.now();
    for (;;) {
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      const { bytesRead } = await fh.read(chunkBuf, 0, CHUNK, totalBytes);
      if (bytesRead <= 0) break;
      const slice = chunkBuf.subarray(0, bytesRead);
      if (rememberedPrefixHash === null && rememberedTarget > totalBytes && rememberedTarget <= totalBytes + bytesRead) {
        const cut = rememberedTarget - totalBytes;
        hasher.update(slice.subarray(0, cut));
        rememberedPrefixHash = hasher.copy().digest("hex");
        if (cut < bytesRead) hasher.update(slice.subarray(cut));
      } else {
        hasher.update(slice);
      }
      if (headLen < TAIL_ANCHOR_BYTES) {
        const take = Math.min(bytesRead, TAIL_ANCHOR_BYTES - headLen);
        headChunks.push(Buffer.from(slice.subarray(0, take)));
        headLen += take;
      }
      tailAnchor = extendTailAnchor(tailAnchor, slice);
      feedAnchorState(anchorState, slice, totalBytes);
      const chunkStartOffset = totalBytes;
      totalBytes += bytesRead;
      const lastNl = slice.lastIndexOf(10);
      if (lastNl >= 0) {
        const blockStart = chunkStartOffset - carry.length;
        const block = carry.length ? Buffer.concat([carry, slice.subarray(0, lastNl + 1)]) : slice.subarray(0, lastNl + 1);
        await applyTranscriptBufferAsync(block, 0, block.length, committedSteps, committedState, ctrl, cpTracker, blockStart);
        completeLen += block.length;
        carry = lastNl + 1 < bytesRead ? Buffer.from(slice.subarray(lastNl + 1)) : Buffer.alloc(0);
      } else {
        carry = carry.length ? Buffer.concat([carry, slice]) : Buffer.from(slice);
      }
      if (ctrl?.signal?.aborted || Date.now() - t0 >= YIELD_SLICE_MS || (ctrl?.prio === 0 && activeHighWork > 0)) {
        await yieldCooperative(ctrl);
        t0 = Date.now();
      }
    }
    let out = committedSteps;
    let state = committedState;
    if (carry.length > 0) {
      cpTracker.valid = false;
      out = committedSteps.slice();
      state = { ...committedState };
      await applyTranscriptBufferAsync(carry, 0, carry.length, out, state, ctrl);
    }
    Object.defineProperty(out, IMMUTABLE_STEPS, { value: true });
    return {
      parsed: {
        out,
        branch: state.branch,
        nativeRevision: state.revision,
        committedSteps,
        committedBranch: committedState.branch,
        committedNativeRevision: committedState.revision,
        committedTail: committedState.tail,
        committedRestored: committedState.restored,
        updates: state.updates || [],
        safeUpdates: state.safeUpdates,
        completeLen,
        rawCheckpoints: cpTracker.valid && cpTracker.blocks.length >= 2 ? cpTracker.blocks : null,
      },
      hasher,
      hash: hasher.copy().digest("hex"),
      headHash: bufferSampleHash(Buffer.concat(headChunks)),
      tailAnchor,
      anchorState,
      byteLength: totalBytes,
      rememberedPrefixHash,
    };
  } finally {
    await fh.close();
  }
}

let activeTranscriptReads = 0;
let activeLowReads = 0;
let activeHugeReads = 0;
let activeHugeCtrl = null;
const transcriptReadWaiters = [];
const MAX_ASYNC_TRANSCRIPT_READS = 2;
const MAX_LOW_TRANSCRIPT_READS = 1;
const MAX_HUGE_TRANSCRIPT_READS = 1;

function canStartReadSlot(prio, isHuge = false) {
  if (activeTranscriptReads >= MAX_ASYNC_TRANSCRIPT_READS) return false;
  if (isHuge && activeHugeReads >= MAX_HUGE_TRANSCRIPT_READS) return false;
  if (prio === 0 && (activeLowReads >= MAX_LOW_TRANSCRIPT_READS || activeHighWork > 0 || transcriptReadWaiters.some(w => w.ctrl.prio > 0 && (!w.isHuge || activeHugeReads < MAX_HUGE_TRANSCRIPT_READS)))) {
    return false;
  }
  return true;
}

function pumpTranscriptReadWaiters() {
  for (;;) {
    if (activeTranscriptReads >= MAX_ASYNC_TRANSCRIPT_READS || !transcriptReadWaiters.length) return;
    let bestIdx = -1;
    for (let i = 0; i < transcriptReadWaiters.length; i++) {
      const w = transcriptReadWaiters[i];
      if (!canStartReadSlot(w.ctrl.prio, w.isHuge)) continue;
      if (bestIdx < 0 || w.ctrl.prio > transcriptReadWaiters[bestIdx].ctrl.prio) {
        bestIdx = i;
        if (w.ctrl.prio === 3) break;
      }
    }
    if (bestIdx < 0) return;
    const [next] = transcriptReadWaiters.splice(bestIdx, 1);
    activeTranscriptReads++;
    const countedLow = next.ctrl.prio === 0;
    if (countedLow) activeLowReads++;
    if (next.isHuge) {
      activeHugeReads++;
      activeHugeCtrl = next.ctrl;
    }
    next.grant(countedLow);
  }
}

async function withTranscriptReadSlot(ctrl, read, isHuge = false) {
  if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
  let waited = false;
  let countedLow = false;
  if (canStartReadSlot(ctrl.prio, isHuge)) {
    activeTranscriptReads++;
    countedLow = ctrl.prio === 0;
    if (countedLow) activeLowReads++;
    if (isHuge) {
      activeHugeReads++;
      activeHugeCtrl = ctrl;
    }
  } else {
    waited = true;
    if (isHuge && activeHugeCtrl && ctrl.prio > activeHugeCtrl.prio) {
      promoteWorkCtrl(activeHugeCtrl, ctrl.prio);
    }
    countedLow = await new Promise((resolve, reject) => {
      let settled = false;
      const cleanup = () => {
        const idx = transcriptReadWaiters.indexOf(entry);
        if (idx >= 0) transcriptReadWaiters.splice(idx, 1);
        ctrl.signal?.removeEventListener("abort", onAbort);
        if (ctrl.onPromote === onPromote) ctrl.onPromote = null;
      };
      const onAbort = () => {
        if (settled) return;
        settled = true;
        cleanup();
        pumpTranscriptReadWaiters();
        reject(abortErr(ctrl.signal));
      };
      const onPromote = () => {
        if (isHuge && activeHugeCtrl && ctrl.prio > activeHugeCtrl.prio) {
          promoteWorkCtrl(activeHugeCtrl, ctrl.prio);
        }
        pumpTranscriptReadWaiters();
      };
      const entry = {
        ctrl,
        isHuge,
        grant(low) {
          if (settled) return;
          settled = true;
          cleanup();
          resolve(low);
        },
      };
      ctrl.onPromote = onPromote;
      ctrl.signal?.addEventListener("abort", onAbort, { once: true });
      transcriptReadWaiters.push(entry);
      if (ctrl.signal?.aborted) onAbort();
    });
  }
  const releaseLowOnPromote = () => {
    if (countedLow && ctrl.prio > 0) {
      countedLow = false;
      activeLowReads--;
      pumpTranscriptReadWaiters();
    }
  };
  ctrl.onPromote = releaseLowOnPromote;
  releaseLowOnPromote();
  try {
    if (ctrl.signal?.aborted) throw abortErr(ctrl.signal);
    return await read(waited);
  } finally {
    if (ctrl.onPromote === releaseLowOnPromote) ctrl.onPromote = null;
    if (countedLow) activeLowReads--;
    if (isHuge) {
      activeHugeReads--;
      if (activeHugeCtrl === ctrl) activeHugeCtrl = null;
    }
    activeTranscriptReads--;
    pumpTranscriptReadWaiters();
  }
}

function touchCachedTranscript(target, entry) {
  if (transcriptCache.get(target) !== entry) return;
  transcriptCache.delete(target);
  transcriptCache.set(target, entry);
}

function withTranscriptCompact(transcript, compact) {
  if (transcript.compact === compact) return transcript;
  const view = { ...transcript, compact };
  const source = verifiedSnapshots.get(transcript);
  if (source) verifiedSnapshots.set(view, source);
  const cur = transcriptCursors.get(transcript);
  if (cur) transcriptCursors.set(view, { ...cur, compact });
  return view;
}

async function transcriptReceiptInfo(receiptFile) {
  try { return await lstatAsync(receiptFile, { bigint: true }); } catch { return undefined; }
}

async function loadTranscriptAsync(brainDir, target, info, receiptFile, receiptInfo, cold, readSeq, ctrl, streamThreshold = STREAM_TRANSCRIPT_BYTES, minBytes = sampledVerifyMinBytes) {
  if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
  const meta = transcriptMeta(brainDir, target, info, receiptInfo, readSeq);
  const { size, volatile, fileMeta, receiptVersion, nowMs, ageMs, pastRacyTick, remembered, cached } = meta;
  const previousFileMeta = cached?.fileMeta;
  const previousReceiptVersion = cached?.receiptVersion;
  const previousTranscript = cached?.transcript;
  const stillCached = () => !!cached && transcriptCache.get(target) === cached &&
    cached.fileMeta === previousFileMeta && cached.receiptVersion === previousReceiptVersion;
  const wakeTranscript = (steps, branch, revision, updates, generation, updateVersion) =>
    buildWakeTranscriptAsync(steps, branch, revision, false, volatile, receiptInfo, receiptFile, updates, generation, updateVersion, ctrl);
  const reuse = async verification => {
    const wakeChanged = previousReceiptVersion !== receiptVersion;
    const unverifiedAppends = verification ? 0 : cached.unverifiedAppends;
    const transcript = wakeChanged
      ? await wakeTranscript(cached.baseSteps, cached.branch, cached.baseRevision, cached.baseUpdates, cached.baseGeneration, cached.baseUpdateVersion)
      : previousTranscript;
    if (stillCached()) {
      Object.assign(cached, verification);
      if (wakeChanged) {
        cached.receiptVersion = receiptVersion;
        cached.transcript = transcript;
        updateTranscriptCacheWeight(target, cached);
      }
      touchCachedTranscript(target, cached);
    }
    const cursorEntry = verification ? { ...cached, ...verification, receiptVersion } : cached;
    attachTranscriptCursor(transcript, target, cursorEntry, !!volatile || !!receiptInfo?.isFile());
    return markVerifiedSnapshot(transcript, target, meta, unverifiedAppends);
  };
  const canStore = () => {
    const currentRevision = transcriptRevisions.get(target);
    return !((transcriptCache.has(target) && !stillCached()) || (currentRevision && currentRevision !== remembered));
  };

  if (cached && cached.byteLength === size) {
    const sameMeta = cached.fileMeta === fileMeta;
    const sharedSame = inheritTargetVerification(target, cached, info, fileMeta);
    if (sharedSame) {
      const nextStable = (sameMeta && !!cached.metaStable) || !!sharedSame.metaStable;
      const ver = {
        fileMeta,
        metaStable: nextStable,
        unverifiedAppends: 0,
        verifiedAt: Math.max(cached.verifiedAt || 0, sharedSame.verifiedAt),
      };
      if (nextStable) return reuse(ver);
    }
    if (cached.fileMeta === fileMeta && cached.metaStable && !(cached.unverifiedAppends > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS)) {
      return reuse();
    }
  }
  if (cached?.dev === info.dev && cached.ino === info.ino && cached.byteLength <= size) {
    const handle = await openAsync(target, "r");
    try {
      if (cached.byteLength === size) {
        const useSampled = cached.byteLength > minBytes && fileMeta === cached.fileMeta && cached.anchorState && cached.hasher;
        if (useSampled) {
          if (await verifySampledAnchorsAsync(handle, size, cached, ctrl)) {
            recordTargetVerified(target, info, fileMeta, size, cached.hash, nowMs, pastRacyTick);
            return await reuse({ fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs });
          }
        } else {
          const { hasher, hash, bytesRead } = await hashPrefixAsync(handle, size, ctrl);
          if (bytesRead === size && hash === cached.hash) {
            recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
            return await reuse({ fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs, hasher });
          }
        }
        if (stillCached()) deleteTranscriptCache(target);
        clearTargetVerifyState(target);
        clearCheckpointIndexes(target);
        clearExtOutputSizeCache(brainDir);
      } else {
        const sharedPrefix = inheritTargetVerification(target, cached, info, cached.fileMeta);
        const curUnverified = sharedPrefix ? 0 : cached.unverifiedAppends;
        const curVerifiedAt = sharedPrefix ? Math.max(cached.verifiedAt || 0, sharedPrefix.verifiedAt) : cached.verifiedAt;
        const isLarge = cached.byteLength > minBytes && !!cached.anchorState && !!cached.hasher;
        const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
        const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
        const anchorStart = cached.byteLength - cached.tailAnchor.length;
        const headLen = Math.min(TAIL_ANCHOR_BYTES, cached.byteLength);
        const headIntact = pastRacyTick || !!cached.headHash &&
          bufferSampleHash(await readRangeAsync(handle, 0, headLen, ctrl)) === cached.headHash;
        const fastAppend = headIntact && cached.byteLength > FULL_PREFIX_VERIFY_BYTES &&
          cached.parsedOffset >= anchorStart && cached.hasher && curUnverified < verifyEveryAppends &&
          nowMs - curVerifiedAt < verifyEveryMs;
        let delta, added, hasher, unverifiedAppends = 0, verifiedAt = nowMs;
        if (fastAppend) {
          const length = size - anchorStart;
          const chunk = await readRangeAsync(handle, anchorStart, length, ctrl);
          if (chunk.length === length && chunk.subarray(0, cached.tailAnchor.length).equals(cached.tailAnchor)) {
            delta = chunk.subarray(cached.parsedOffset - anchorStart);
            added = chunk.subarray(cached.tailAnchor.length);
            hasher = cached.hasher.copy().update(added);
            unverifiedAppends = curUnverified + 1;
            verifiedAt = curVerifiedAt;
          }
        } else if (isLarge && headIntact && cached.parsedOffset >= anchorStart) {
          const length = size - anchorStart;
          const chunk = await readRangeAsync(handle, anchorStart, length, ctrl);
          if (chunk.length === length && chunk.subarray(0, cached.tailAnchor.length).equals(cached.tailAnchor) &&
              await verifySampledAnchorsAsync(handle, cached.byteLength, cached, ctrl, { skipTail: true, skipHead: !pastRacyTick })) {
            delta = chunk.subarray(cached.parsedOffset - anchorStart);
            added = chunk.subarray(cached.tailAnchor.length);
            hasher = cached.hasher.copy().update(added);
          }
        } else if (!isLarge) {
          const prefix = await hashPrefixAsync(handle, cached.byteLength, ctrl);
          if (prefix.bytesRead === cached.byteLength && prefix.hash === cached.hash) {
            const length = size - cached.parsedOffset;
            const chunk = await readRangeAsync(handle, cached.parsedOffset, length, ctrl);
            if (chunk.length === length) {
              delta = chunk;
              added = chunk.subarray(cached.byteLength - cached.parsedOffset);
              hasher = prefix.hasher.update(added);
            }
          }
        }
        if (delta) {
          const parsed = await parseTranscriptBufferAsync(delta, cached.committedSteps, cached.committedBranch,
            cached.committedNativeRevision, cached.committedTail, cached.committedRestored, ctrl);
          const hash = hasher.copy().digest("hex");
          const revision = remembered?.branch === parsed.branch && remembered.nativeRevision === parsed.nativeRevision
            ? remembered.revision : parsed.nativeRevision;
          const store = canStore();
          if (parsed.updates?.length > 0 || parsed.branch !== cached.branch || parsed.committedTail || parsed.committedRestored) {
            clearCheckpointIndexes(target);
          }
          if (unverifiedAppends === 0) {
            recordTargetVerified(target, info, fileMeta, size, hash, verifiedAt, pastRacyTick);
          }
          const revisionInfo = recordTranscriptRev(target, size, hash, parsed, revision, remembered, readSeq, true);
          const transcript = await wakeTranscript(parsed.out, parsed.branch, revision,
            revisionInfo.updates, revisionInfo.generation, revisionInfo.updateVersion);
          const nextAnchorState = feedAnchorState(cloneAnchorState(cached.anchorState) || createAnchorState(minBytes), added, cached.byteLength);
          const entry = makeTranscriptEntry(brainDir, cold, info, meta, size, cached.parsedOffset + parsed.completeLen,
            parsed, hash, hasher, cached.headHash, extendTailAnchor(cached.tailAnchor, added), nextAnchorState,
            unverifiedAppends, verifiedAt, revision, revisionInfo.updates, revisionInfo.generation,
            revisionInfo.updateVersion, transcript);
          if (store) storeTranscriptCache(target, entry);
          attachTranscriptCursor(transcript, target, entry, !!volatile || !!receiptInfo?.isFile());
          return markVerifiedSnapshot(transcript, target, meta, unverifiedAppends);
        }
        if (stillCached()) deleteTranscriptCache(target);
        clearTargetVerifyState(target);
        clearCheckpointIndexes(target);
        clearExtOutputSizeCache(brainDir);
      }
    } finally {
      await handle.close();
    }
  }

  let parsed, hasher, hash, headHash, tailAnchor, anchorState, byteLength, rememberedPrefixHash;
  if (size > streamThreshold) {
    ({ parsed, hasher, hash, headHash, tailAnchor, anchorState, byteLength, rememberedPrefixHash } =
      await readWholeTranscriptStreamAsync(target, remembered, ctrl, minBytes));
  } else {
    let buffer = await readFileAsync(target);
    if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
    if (buffer.length === 0 && cached?.baseSteps?.length > 0 && ageMs < RACY_SEC_MS) {
      await new Promise((r) => setTimeout(r, 30));
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      buffer = await readFileAsync(target);
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      if (buffer.length === 0) return reuse();
    }
    parsed = await parseTranscriptBufferAsync(buffer, undefined, undefined, undefined, undefined, undefined, ctrl);
    const prefixLen = remembered?.branch === parsed.branch && buffer.length >= remembered.byteLength ? remembered.byteLength : -1;
    ({ hasher, prefixHash: rememberedPrefixHash } = await hashBufferAsync(buffer, ctrl, prefixLen));
    hash = hasher.copy().digest("hex");
    headHash = bufferSampleHash(buffer, 0, Math.min(TAIL_ANCHOR_BYTES, buffer.length));
    tailAnchor = Buffer.from(buffer.subarray(Math.max(0, buffer.length - TAIL_ANCHOR_BYTES)));
    anchorState = feedAnchorState(createAnchorState(minBytes), buffer, 0);
    byteLength = buffer.length;
  }
  let revision = parsed.nativeRevision;
  let extInvalid = !!cached;
  if (remembered) {
    if (remembered.branch === parsed.branch && byteLength >= remembered.byteLength && rememberedPrefixHash === remembered.hash) {
      if (parsed.nativeRevision === remembered.nativeRevision) revision = remembered.revision;
    } else {
      extInvalid = true;
      if (remembered.branch === parsed.branch) revision = hash.slice(0, 20);
    }
  }
  if (extInvalid) {
    clearExtOutputSizeCache(brainDir);
    clearCheckpointIndexes(target);
  }
  const store = canStore();
  const revisionInfo = recordTranscriptRev(target, byteLength, hash, parsed, revision, remembered, readSeq, false);
  const transcript = await wakeTranscript(parsed.out, parsed.branch, revision,
    revisionInfo.updates, revisionInfo.generation, revisionInfo.updateVersion);
  if (byteLength !== size || (byteLength === 0 && lastContentReadVersions.has(target))) {
    if (store && stillCached()) deleteTranscriptCache(target);
    clearTargetVerifyState(target);
    clearCheckpointIndexes(target);
    return transcript;
  }
  recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
  const entry = makeTranscriptEntry(brainDir, cold, info, meta, size, parsed.completeLen,
    parsed, hash, hasher, headHash, tailAnchor, anchorState, 0, nowMs, revision, revisionInfo.updates,
    revisionInfo.generation, revisionInfo.updateVersion, transcript);
  if (store) storeTranscriptCache(target, entry);
  attachTranscriptCursor(transcript, target, entry, !!volatile || !!receiptInfo?.isFile());
  return markVerifiedSnapshot(transcript, target, meta, 0);
}

function settledAsyncTranscript(target, info, fileMeta, receiptVersion) {
  const cached = transcriptCache.get(target);
  if (!cached || cached.receiptVersion !== receiptVersion) return null;
  if (cached.byteLength === Number(info.size)) {
    const sameMeta = cached.fileMeta === fileMeta;
    const shared = inheritTargetVerification(target, cached, info, fileMeta);
    if (shared && (sameMeta || shared.metaStable)) {
      cached.unverifiedAppends = 0;
      cached.verifiedAt = Math.max(cached.verifiedAt || 0, shared.verifiedAt);
      cached.fileMeta = fileMeta;
      cached.metaStable = (sameMeta && !!cached.metaStable) || !!shared.metaStable;
    }
  }
  if (!cached.metaStable || cached.fileMeta !== fileMeta) return null;
  if (cached.unverifiedAppends && Date.now() - Math.max(Number(info.mtimeMs), Number(info.ctimeMs)) >= DEFERRED_VERIFY_IDLE_MS) return null;
  touchTranscriptRevision(target);
  touchCachedTranscript(target, cached);
  return markVerifiedSnapshot(cached.transcript, target, { fileMeta, receiptVersion }, cached.unverifiedAppends);
}

async function readCheckpointSliceAsync(target, byteStart, byteEnd, expectedStepCount, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  const length = byteEnd - byteStart;
  if (!target || byteStart < 0 || length <= 0 || expectedStepCount <= 0) return null;
  const reqPrio = normalizePriority(opts?.priority ?? "high");
  const effPrio = Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const endHigh = effPrio >= 2 ? beginHighWork() : null;
  const ctrl = makeWorkCtrl(effPrio, reqSignal, opts?._parentCtrl);
  try {
    return await withTranscriptReadSlot(ctrl, async () => {
      const handle = await openAsync(target, "r");
      try {
        const buf = await readRangeAsync(handle, byteStart, length, ctrl);
        if (buf.length !== length) return null;
        const parsed = await parseTranscriptBufferAsync(buf, undefined, "", "", undefined, undefined, ctrl);
        if (parsed.out.length !== expectedStepCount || parsed.branch || parsed.committedTail || parsed.committedRestored) {
          return null;
        }
        return parsed.out;
      } finally {
        await handle.close();
      }
    }, length > HUGE_TRANSCRIPT_READ_BYTES);
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return null;
  } finally {
    ctrl.cleanup?.();
    endHigh?.();
  }
}

function awaitFlightWithSignal(flight, signal) {
  if (!signal) {
    flight.waiters++;
    return flight.promise.finally(() => {
      flight.waiters--;
    });
  }
  if (signal.aborted) {
    if (flight.waiters === 0 && !flight.settled) {
      flight.onCancel?.();
      flight.ctrl.abort(signal.reason);
    }
    return Promise.reject(abortErr(signal));
  }
  flight.waiters++;
  return new Promise((resolve, reject) => {
    let settled = false;
    const leave = (aborted) => {
      if (settled) return;
      settled = true;
      signal.removeEventListener("abort", onAbort);
      if (--flight.waiters === 0 && !flight.settled && aborted) {
        flight.onCancel?.();
        flight.ctrl.abort(signal.reason);
      }
    };
    const onAbort = () => {
      leave(true);
      reject(abortErr(signal));
    };
    signal.addEventListener("abort", onAbort, { once: true });
    flight.promise.then(
      val => { if (!settled) { leave(false); resolve(val); } },
      err => { if (!settled) { leave(false); reject(err); } },
    );
  });
}

async function readTranscriptAsync(brainDir, full = false, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  const reqPrio = normalizePriority(opts?.priority ?? (opts?.cold ? "low" : "normal"));
  const currentPrio = () => Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const streamThreshold = typeof opts?.streamThreshold === "number" && opts.streamThreshold >= 0 ? opts.streamThreshold : STREAM_TRANSCRIPT_BYTES;
  const minBytes = resolveSampledMinBytes(opts);
  const endHigh = currentPrio() >= 2 ? beginHighWork() : null;
  const readSeq = ++transcriptReadSerial;
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  const receiptFile = join(brainDir, WAKE_RECEIPTS);
  const stat = target => statAsync(target, { bigint: true });
  const versionKey = (target, info, receiptInfo) => `${target}|${fileStatKey(info)}|${wakeVersion(receiptInfo, volatileWakes.get(brainDir))}`;
  try {
    for (;;) {
      if (reqSignal?.aborted) throw abortErr(reqSignal);
      let target = file;
      let info;
      try { info = await stat(target); } catch {
        if (full) {
          target = join(logs, "transcript.jsonl");
          try { info = await stat(target); } catch {}
        }
      }
      if (!info) return missingTranscript(file, readSeq);
      missingTranscriptVersions.delete(file);
      const compact = target !== file;
      let receiptInfo = await transcriptReceiptInfo(receiptFile);
      if (reqSignal?.aborted) throw abortErr(reqSignal);
      const key = versionKey(target, info, receiptInfo);
      let flight = transcriptFlights.get(key);
      if (flight) {
        if (opts?._parentCtrl?.children) {
          opts._parentCtrl.children.add(flight.ctrl);
        }
        promoteWorkCtrl(flight.ctrl, currentPrio());
      } else {
        const hit = settledAsyncTranscript(target, info, fileStatKey(info), wakeVersion(receiptInfo, volatileWakes.get(brainDir)));
        if (hit) return withTranscriptCompact(hit, compact);
        const ctrl = makeWorkCtrl(currentPrio(), undefined, opts?._parentCtrl);
        const entry = {
          ctrl,
          waiters: 0,
          settled: false,
          onCancel() {
            if (transcriptFlights.get(key) === entry) transcriptFlights.delete(key);
          },
          promise: null,
        };
        const isHuge = willBeHugeRead(info, fileStatKey(info), transcriptCache.get(target), minBytes);
        entry.promise = withTranscriptReadSlot(ctrl, async waited => {
          if (waited) {
            info = await stat(target);
            receiptInfo = await transcriptReceiptInfo(receiptFile);
          }
          return loadTranscriptAsync(brainDir, target, info, receiptFile, receiptInfo, opts?.cold === true, readSeq, ctrl, streamThreshold, minBytes);
        }, isHuge).finally(() => {
          entry.settled = true;
          ctrl.cleanup?.();
          if (transcriptFlights.get(key) === entry) transcriptFlights.delete(key);
        });
        entry.promise.catch(() => {});
        transcriptFlights.set(key, entry);
        flight = entry;
      }
      try {
        return withTranscriptCompact(await awaitFlightWithSignal(flight, reqSignal), compact);
      } finally {
        opts?._parentCtrl?.children?.delete(flight.ctrl);
      }
    }
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return full ? withTranscriptCompact(await readTranscriptAsync(brainDir, false, opts), true)
      : missingTranscript(file, readSeq);
  } finally {
    endHigh?.();
  }
}

const NATIVE_WORKING_STATUSES=new Set(["CASCADE_RUN_STATUS_RUNNING","CASCADE_RUN_STATUS_CANCELING","CASCADE_RUN_STATUS_BUSY"]);function nativeWorking(summary){return!summary?.killed&&(NATIVE_WORKING_STATUSES.has(summary?.status)||!!summary?.not_fully_idle)}function transcriptStatus(steps,summary){return transcriptState(steps,summary).status}function isCompactCommand(text){return/^\/compact(?:\s|$)/i.test(String(text||"").trim())}function transcriptStateEvidence(steps) {
  const lastIdx = steps.findLastIndex((step) =>
    ["USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "ERROR_MESSAGE"].includes(step?.type) &&
    !(step.type === "USER_INPUT" && isCompactCommand(cleanUserText(step.content))));
  const last = lastIdx >= 0 ? steps[lastIdx] : undefined;
  let turnFailed = false;
  for (let i = lastIdx; i >= 0; i--) {
    const step = steps[i];
    if (step?.type === "PERSONA_AUTONOMOUS_WAKE" || step?.[OBSERVED_WAKE]) break;
    if (step?.type === "ERROR_MESSAGE") {
      turnFailed = true;
      break;
    }
    if (step?.type === "USER_INPUT" && !isCompactCommand(cleanUserText(step.content))) {
      if (step.prompt_notice?.error) turnFailed = true;
      if (!step.steered && (!step.source || step.source === "USER_EXPLICIT")) break;
    }
  }
  return {
    empty: steps.length === 0,
    last: last && {
      index: last.step_index,
      type: last.type,
      failed: turnFailed || ["ERROR", "CANCELLED", "CANCELED"].includes(last.status),
      completed: completedReply(last),
    },
  };
}

function transcriptStateFromEvidence({ last, empty }, summary, opts) {
  if (summary?.killed) return { status: "idle" };
  if (nativeWorking(summary)) return { status: "working" };
  const quietIdle = opts?.quietUnspecified === true && !!summary &&
    (summary.status == null || summary.status === "" || summary.status === "CASCADE_RUN_STATUS_UNSPECIFIED");
  if (!last) {
    return empty && (summary?.status === "CASCADE_RUN_STATUS_IDLE" || quietIdle) && summary.step_count === 0
      ? { status: "idle" } : { status: "unknown", reason: "no_relevant_step" };
  }
  if (last.failed) return { status: "idle" };
  if (!summary) return { status: "unknown", reason: "no_summary" };
  if (summary.status !== "CASCADE_RUN_STATUS_IDLE" && !quietIdle) return { status: "unknown", reason: "summary_not_idle" };
  if (!Number.isInteger(last.index)) return { status: "unknown", reason: "no_step_index" };
  if (!(summary.step_count > last.index)) return { status: "unknown", reason: "summary_behind" };
  return { status: last.completed ? "done" : "idle" };
}

function transcriptState(steps, summary, opts) {
  return transcriptStateFromEvidence(transcriptStateEvidence(steps), summary, opts);
}
function workspacePathOf(summary,fallbackCwd="",skip=null){if(Array.isArray(summary?.WorkspaceURIs)&&summary.WorkspaceURIs.length>0)for(const raw of summary.WorkspaceURIs){if(typeof raw!="string")continue;const u=raw.trim();if(!u||u.includes("\0"))continue;let p=u;if(/^file:\/\//i.test(u))try{const parsed=new URL(u);if(parsed.hostname&&parsed.hostname.toLowerCase()!=="localhost"||parsed.pathname.startsWith("//")||(p=decodeURIComponent(parsed.pathname),p.startsWith("//")||p.includes("\0")))continue;/^\/[A-Za-z]:\//.test(p)&&(p=p.slice(1))}catch{continue}if(p&&!p.includes("\0")&&!(skip&&skip(p)))return p}return fallbackCwd}function personaModeToAgy(mode){switch(mode){case"plan":return"plan";case"acceptEdits":return"accept-edits";case"auto":return"auto";case"bypassPermissions":return"accept-edits";default:return"default"}}function agyModeToPersona(mode){switch(mode){case"auto":return"auto";case"plan":return"plan";case"accept-edits":return"acceptEdits";default:return"default"}}const AGY_CONTEXT_LABEL=/Content of persona-context:\/\/[^\s<>]+:\r?\n/g,AGY_CONTEXT_OPEN=CONTEXT_OPEN_RE,AGY_CONTEXT_TAG=CONTEXT_TAG_RE,AGY_TRAILING_VIEW_ERRORS=/(?:^|\n)<persona-view-errors\b[^>]*>[\s\S]*?<\/persona-view-errors>\s*$/i;function agyHasUserParagraph(text){let blank=!1;for(const line of text.split(`
`).slice(1)){const trimmed=line.trim();if(!trimmed){blank=!0;continue}if(blank&&!trimmed.startsWith("<"))return!0;blank=!1}return!1}function agyResourceEnd(text,open,allowUserBoundary){let depth=0,firstNested=-1,m;for(AGY_CONTEXT_TAG.lastIndex=open;m=AGY_CONTEXT_TAG.exec(text);){const raw=m[0].trim();if(raw.startsWith("</")){if(--depth<0)return-1;if(depth===1&&firstNested<0&&(firstNested=AGY_CONTEXT_TAG.lastIndex),depth===0)return allowUserBoundary&&firstNested>=0&&agyHasUserParagraph(text.slice(firstNested,AGY_CONTEXT_TAG.lastIndex))?firstNested:AGY_CONTEXT_TAG.lastIndex}else raw.endsWith("/>")||depth++}return-1}function agyStripContextResources(text){for(let start=0;start<text.length;){AGY_CONTEXT_LABEL.lastIndex=start;const label=AGY_CONTEXT_LABEL.exec(text);if(!label)break;const at=label.index;if(at>0&&text[at-1]!==`
`){start=at+label[0].length;continue}const openAt=at+label[0].length;if(!AGY_CONTEXT_OPEN.test(text.slice(openAt))){start=openAt;continue}const end=agyResourceEnd(text,openAt,!!text.slice(0,at).trim());if(end<0){start=openAt;continue}const before=text.slice(0,at).replace(/[\r\n]+$/,""),after=text.slice(end).replace(/^[\r\n]+/,"");text=before&&after?`${before}

${after}`:before||after,start=before.length}return text}cleanUserText=function(raw){if(typeof raw!="string")return"";const m=USER_REQ_RE.exec(raw);let body=m?m[1]:raw,prev;do prev=body,body=stripSnapshotBlocks(agyStripContextResources(body).replace(AGY_TRAILING_VIEW_ERRORS,"")).replace(SNAPSHOT_END_RE,"");while(body!==prev);if(body=body.trim(),m&&m[1].endsWith("/compact")&&(m[1].slice(0,-8).includes("/compact")||AGY_TRUNCATED_RE.test(m[1]))){const c=AGY_COMPACT_TAIL_RE.exec(body);c&&(body=(c[1]+(c[2]==="</attached_images>"?c[2]:"")).trim())}return body};export{HUGE_TRANSCRIPT_READ_BYTES,SAMPLED_VERIFY_MIN_BYTES,isUpdateStepsTool,hasExternalOutput,LABEL,LIVE_TOOL_USE_ID,MAX_TRANSCRIPT_CACHE_BYTES,PREFIX,RUNTIME,abortErr,agyModeToPersona,beginHighWork,captureTranscriptCursor,cleanAssistantText,cleanGenericOutput,cleanUserText,clearCheckpointIndexes,clearExtOutputSizeCache,clearPagingBrain,completedReply,externalOutputMetaOf,finishTurnDuration,forkReplyPosition,forkStepIndex,getCachedTranscriptSteps,getCheckpointIndex,getTranscriptRawCheckpoints,hasCachedItems,hasCachedTranscript,hydrateExternalSizesAsync,hydrateExternalSizesSync,insertTurnDuration,isCompactCommand,isObservedWake,itemWeight,lookupCachedItem,makeWorkCtrl,mapElicitationAnswer,mapElicitationRequest,mapPermissionToolCall,mapToolCall,mapToolInput,mapToolName,modelWork,nativeWorking,normalizePriority,personaModeToAgy,pinPagingBrain,promoteWorkCtrl,protectActiveTranscript,protectBrainDir,readCheckpointSliceAsync,readTranscript,readTranscriptAsync,readTranscriptDeltaAsync,readTranscriptDeltaSync,readTranscriptSteps,releaseColdTranscriptCaches,rememberObservedWake,saveCheckpointIndex,setSampledVerifyMinBytes,captureStepIds,stepWeight,stepsMaxSeq,stepsPrefixMatchesIds,stepsToItems,stepsToItemsAsync,stepsWeightRange,toAgyId,toPersonaId,touchTranscriptRevision,transcriptState,transcriptStateEvidence,transcriptStateFromEvidence,transcriptStatus,transcriptVersion,verifiedTranscriptVersion,workspacePathOf};
