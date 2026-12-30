package web

import (
	"os/exec"
	"testing"
)

func TestRequiredExecutionRecoveryControl(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('node:fs'),assert=require('node:assert/strict');
const code=fs.readFileSync('app/approvals.js','utf8');
const start=code.indexOf('function canRecoverScript('),end=code.indexOf('function advancedScriptRecoveryHTML(',start);
assert(start>=0&&end>start);
const isScriptWorkflowNode=n=>n.type==='script',nodeNeedsRoutingDecision=()=>false,canDecideRun=()=>true;
eval(code.slice(start,end));
for(const paused of [false,true]){
  const run={status:paused?'waiting':'failed',pauseRequested:paused,nodes:{check:{status:paused?'waiting_approval':'failed'}}};
  assert.equal(canRecoverScript(run,{id:'check',type:'script'}),true);
  assert.equal(canRecoverScript(run,{id:'check',type:'script',requireExecution:true}),false);
}
const editor=fs.readFileSync('app/flows.js','utf8');
assert(editor.includes('data-p="requireExecution"'));
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("required execution control: %v\n%s", err, out)
	}
}
