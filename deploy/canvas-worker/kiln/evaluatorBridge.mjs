import {createInterface} from "node:readline";
import {renderGLBViaSubprocess,encodeRenderResultV2} from "@instruktlabs/kiln/evaluator";
const controller = new AbortController();
const lines = createInterface({input:process.stdin,crlfDelay:Infinity});
let started = false;
let inputBytes = 0;
lines.on("line", line => {
  inputBytes += Buffer.byteLength(line);
  if(inputBytes > 1024*1024){controller.abort();process.exitCode=1;lines.close();process.stdin.destroy();return;}
  let input;
  try {input=JSON.parse(line);} catch {controller.abort();process.exitCode=1;lines.close();process.stdin.destroy();return;}
  if(input.cancel===true){controller.abort();return;}
  if(started){controller.abort();return;}
  started=true;
  void (async()=>{
    try {
      const result=await renderGLBViaSubprocess(input.code,input.options,{...input.controls,signal:controller.signal,maxHeapMb:512});
      if(result.tris>50000) throw new Error("模型超过 50000 个三角形，请降低几何细分或拆分资产");
      process.stdout.write(JSON.stringify(encodeRenderResultV2("toonflowKiln",result)));
    } catch(error) {
      process.exitCode=1;
      process.stderr.write(error instanceof Error?error.message:"Kiln 编译失败");
    } finally {lines.close();process.stdin.destroy();}
  })();
});
lines.on("close",()=>{if(!started)process.exitCode=1;});
process.once("SIGTERM",()=>controller.abort());
