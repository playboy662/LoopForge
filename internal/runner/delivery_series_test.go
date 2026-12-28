package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// A disposable, disconnected collection with a different naming scheme from
// any real project. The one writable directory survives container replacement.
const seriesServer = `
const fs=require('fs'),file='/data/list'
if(!fs.existsSync(file))fs.writeFileSync(file,JSON.stringify([
 {uid:'2',tag:'beta',label:'old'},{uid:'3',tag:'gamma',label:'blue'},{uid:'4',tag:'delta',label:'gold'}
]))
require('http').createServer(async(req,res)=>{
 const u=new URL(req.url,'http://127.0.0.1')
 const all=JSON.parse(fs.readFileSync(file))
 if(u.pathname==='/'){
 res.setHeader('Content-Type','text/html;charset=utf-8')
 res.end('<input id="draft"><button id="add">add</button><button id="edit">edit</button>'+
 '<button id="open">open</button><dialog id="box">gamma blue<button id="abort">abort</button></dialog>'+
 '<button id="ask">ask</button><dialog id="trash"><p>编号：<strong>delta</strong>，名称：<span>gold</span>？</p><button id="remove">remove</button></dialog>'+
 '<input id="filter"><button id="find">find</button><section></section>'+
 '<script>const el=id=>document.getElementById(id);'+
 'const write=(method,path,tag)=>fetch("/records"+path,{method,body:JSON.stringify({tag,label:el("draft").value}),headers:{"Content-Type":"application/json"}});'+
 'el("add").onclick=()=>write("POST","","alpha");el("edit").onclick=()=>write("PUT","/2","beta");'+
 'el("open").onclick=()=>el("box").showModal();el("abort").onclick=()=>el("box").close();'+
 'el("ask").onclick=()=>el("trash").showModal();el("remove").onclick=()=>{el("trash").close();write("DELETE","/4")};'+
 'el("find").onclick=async()=>{const r=await fetch("/records?tag="+el("filter").value);const list=(await r.json()).payload.list;'+
 'document.querySelector("section").innerHTML=list.length?list.map(x=>"<article><b>"+x.tag+"</b><i>"+x.label+"</i></article>").join(""):"<small>missing</small>"};</script>')
 return
 }
 const send=value=>{res.setHeader('Content-Type','application/json');res.end(JSON.stringify(value))}
 if(req.method==='GET'){
 const list=all.filter(x=>x.tag===u.searchParams.get('tag'))
 send({ok:true,payload:{list,size:list.length}});return
 }
 let raw='';for await (const c of req)raw+=c
 if(req.method==='POST')all.push({uid:'1',...JSON.parse(raw)})
 if(req.method==='PUT')all[0]={uid:'2',...JSON.parse(raw)}
 if(req.method==='DELETE')all.splice(2,1)
 fs.writeFileSync(file,JSON.stringify(all))
 send({ok:true})
}).listen(13983,'127.0.0.1')
`

const seriesCriterion = `{"mode":"restart","control":"remove","inputs":["red","green"],"expected":"green",
 "series":{"key":"tag","query":"find","empty":"missing","idField":"uid","rowsPath":"payload.list","countPath":"payload.size","successPath":"ok","checks":[
 {"method":"POST","control":"add","read":"/records?tag=alpha","status":200,"row":{"tag":"alpha","label":"red"}},
 {"method":"PUT","control":"edit","read":"/records?tag=beta","status":200,"row":{"tag":"beta","label":"green"}},
 {"method":"CANCEL","control":"abort","read":"/records?tag=gamma","row":{"tag":"gamma","label":"blue"}},
 {"method":"DELETE","confirmText":"编号：{tag}，名称：{label}？","control":"remove","read":"/records?tag=delta","status":200,"row":{"tag":"delta","label":"gold"}}]}}`
const seriesPlan = `{"cases":[{"id":"batch","actions":[
 {"key":"alpha","actions":[{"op":"fill","selector":"#draft","value":"red"},{"op":"click","selector":"#add"}]},
 {"key":"beta","actions":[{"op":"fill","selector":"#draft","value":"green"},{"op":"click","selector":"#edit"}]},
 {"key":"gamma","confirm":"#box","actions":[{"op":"click","selector":"#open"},{"op":"click","selector":"#abort"}]},
 {"key":"delta","confirm":"#trash","actions":[{"op":"click","selector":"#ask"},{"op":"click","selector":"#remove"}]}],
 "restart":{"query":{"input":"#filter","button":"#find","rows":"article","cells":{"tag":"b","label":"i"},"empty":"small"}}}]}`

func seriesFixture(t *testing.T, condition, raw string) (domain.DeliveryVerification, deliveryPlan) {
	t.Helper()
	v := domain.DeliveryVerification{Project: "sample", Issue: "demo", Workspace: "parent", Run: "current", Runner: "local", Repository: "fixture", Attempt: 2, Commit: strings.Repeat("f", 40), Inputs: strings.Repeat("e", 64)}
	if err := domain.BindReviewedCriteria(&v, []domain.Artifact{{Path: "delivery/confirmed/cases/demo.md", Content: "## [batch] synthetic\n验收条件 " + strings.ReplaceAll(condition, "\n", "")}}); err != nil {
		t.Fatal(err)
	}
	var plan deliveryPlan
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil {
		t.Fatal(err)
	}
	return v, plan
}

func TestDeliverySeriesPlan(t *testing.T) {
	v, plan := seriesFixture(t, seriesCriterion, seriesPlan)
	c := v.Criteria["batch"]
	a := plan.Cases[0]
	if _, ok := c.SeriesPlan(a.Actions, a.Restart.Query); !ok {
		t.Fatal("valid series rejected")
	}
	if c.Series.Checks[2].Confirmation("tag") != "gamma blue" || c.Series.Checks[3].Confirmation("tag") != "编号：delta，名称：gold？" {
		t.Fatal("reviewed confirmation")
	}
	for _, text := range []string{"{tag}", "{tag} {label} {tag}", "{missing} {label}", "{tag}99 {label}", "3{tag} {label}", "{tag}{label}", "{tag} {label}}"} {
		bad := c.Series.Checks[3]
		bad.ConfirmText = text
		if bad.Confirmation("tag") != "" {
			t.Fatal("ambiguous confirmation", text)
		}
	}
	for _, change := range []string{"alpha", "unknown"} {
		if _, ok := c.SeriesPlan(json.RawMessage(strings.Replace(string(a.Actions), "beta", change, 1)), a.Restart.Query); ok {
			t.Fatal("wrong item accepted")
		}
	}
	for _, change := range []string{"//host/x?tag=alpha", "/x?tag=beta", "/x?tag=alpha&token=x", "/x?tag=alpha&tag=alpha"} {
		var bad domain.DeliveryCriterion
		if json.Unmarshal([]byte(strings.Replace(seriesCriterion, "/records?tag=alpha", change, 1)), &bad) != nil || bad.Valid() {
			t.Fatal("bad read accepted")
		}
	}
	for _, bad := range []string{
		strings.Replace(string(a.Actions), "green", "other", 1),
		strings.Replace(string(a.Actions), `"confirm":"#box",`, "", 1),
		strings.Replace(string(a.Actions), `"confirm":"#box",`, `"confirm":"#box","confirmText":"override",`, 1),
		strings.Replace(string(a.Actions), `"key":"alpha"`, `"expected":"red","key":"alpha"`, 1),
		`[]`, `[{"op":"fill","selector":"input","value":"red"}]`,
	} {
		if _, ok := c.SeriesPlan(json.RawMessage(bad), a.Restart.Query); ok {
			t.Fatal("unreviewed plan")
		}
	}
	if _, ok := c.SeriesPlan(a.Actions, nil); ok {
		t.Fatal("downgrade")
	}
	c.Series.Checks[1] = c.Series.Checks[0]
	if c.Valid() {
		t.Fatal("duplicate item accepted")
	}
}

func TestDeliverySeriesBrowser(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_BROWSER") != "1" {
		t.Skip("isolated Docker fixture not requested")
	}
	run := func(t *testing.T, source, condition, raw string) (domain.DeliveryVerification, domain.DeliveryEvidence, error) {
		t.Helper()
		v, plan := seriesFixture(t, condition, raw)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, sub := range []string{"app", "data"} {
			if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "app", "app.cjs"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		service := testedService{dir: dir, scope: v, image: os.Getenv("LOOPFORGE_DELIVERY_IMAGE"), browser: os.Getenv("AGENTFLOW_BROWSER_IMAGE")}
		defer func() {
			if err := service.remove(); err != nil {
				t.Error(err)
			}
		}()
		r, err := service.runCases(context.Background(), application{Build: []string{"node", "--check", "app.cjs"}, Serve: []string{"node", "app.cjs"}, Port: 13983}, "demo-task", plan)
		return v, r, err
	}
	v, r, err := run(t, seriesServer, seriesCriterion, seriesPlan)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > domain.MaxInlineRunnerArtifactBytes {
		t.Fatal("invalid receipt size")
	}
	var roundTrip domain.DeliveryEvidence
	if json.Unmarshal(b, &roundTrip) != nil || roundTrip.Validate(v) != nil {
		t.Fatal("round trip")
	}
	raw, _ := json.Marshal(roundTrip)
	if string(raw) != string(b) {
		t.Fatal("noncanonical report")
	}
	t.Logf("two live phases, %d checks, report %d bytes", len(r.Cases[0].Trace.Phases[0].Reads), len(b))
	for name, mutate := range map[string]func(*domain.DeliveryEvidence){
		"cancel-confirm-prefix": func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Operations[2].Confirmation = "gamma99 blue" },
		"missing-confirmation":  func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Operations[3].Confirmation = "" },
		"swapped-confirmation": func(e *domain.DeliveryEvidence) {
			e.Cases[0].Trace.Operations[3].Confirmation = "编号：gold，名称：delta？"
		},
		"wrong-confirmation-op":  func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Operations[0].Confirmation = "alpha red" },
		"no-read-assertions":     func(e *domain.DeliveryEvidence) { e.Cases[0].Assertions = []string{"placeholder"} },
		"forged-matching-hashes": func(e *domain.DeliveryEvidence) { e.Before = strings.Repeat("a", 64); e.After = e.Before },
		"wrong-url":              func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Phases[1].Reads[0].Read = "/other" },
		"no-refresh":             func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Phases[0].Stage = "restart" },
		"write-status":           func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Operations[0].Response = "POST /records 202" },
		"missing":                func(e *domain.DeliveryEvidence) { p := &e.Cases[0].Trace.Phases[1]; p.Reads = p.Reads[:3] },
		"repeated":               func(e *domain.DeliveryEvidence) { p := &e.Cases[0].Trace.Phases[0]; p.Reads[1] = p.Reads[0] },
		"wrong-case":             func(e *domain.DeliveryEvidence) { e.Cases[0].ID = "other" },
		"round":                  func(e *domain.DeliveryEvidence) { e.Verification.Attempt++ },
		"task":                   func(e *domain.DeliveryEvidence) { e.Task = "another" },
		"value":                  func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Phases[1].Reads[1].JSON[0]["label"] = "other" },
		"page":                   func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Phases[0].Reads[1].Page[0]["label"] = "other" },
		"count":                  func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Phases[1].Reads[3].Count = nil },
		"cancel":                 func(e *domain.DeliveryEvidence) { e.Cases[0].Trace.Operations[2].After = e.After },
		"write": func(e *domain.DeliveryEvidence) {
			p := &e.Cases[0].Trace.Phases[1]
			p.Requests = append(p.Requests, "DELETE /records/1 200")
		},
		"not-restarted": func(e *domain.DeliveryEvidence) { p := e.Cases[0].Trace.Phases; p[1].Instance = p[0].Instance },
		"downgrade":     func(e *domain.DeliveryEvidence) { e.Cases[0].Trace = nil },
	} {
		t.Run(name, func(t *testing.T) {
			var bad domain.DeliveryEvidence
			if json.Unmarshal(b, &bad) != nil {
				t.Fatal("decode")
			}
			mutate(&bad)
			// Reject a wrong dialog even if both operation bindings are recomputed.
			if strings.Contains(name, "confirm") {
				c := bad.Cases[0]
				for i, image := range [][]byte{bad.BeforeScreenshot, c.Screenshot} {
					p := &c.Trace.Phases[i]
					p.Binding = p.Bind(v, bad.Task, c.ID, c.Actions, c.Trace.Operations, image)
				}
			}
			if bad.Validate(v) == nil {
				t.Fatal("invalid report accepted")
			}
		})
	}
	t.Run("different-fields-and-count", func(t *testing.T) {
		rename := strings.NewReplacer("listen", "listen", "records", "widgets", "uid", "ref", "tag", "slug", "label", "tone", "payload", "result", "list", "items", "size", "total")
		// This version only adds one row and checks one existing row, including
		// an alternate identifier, envelope, field set and collection endpoint.
		c := `{"mode":"restart","control":"add","inputs":["red"],"expected":"red","series":{"key":"tag","idField":"uid","query":"find","empty":"missing","rowsPath":"payload.list","countPath":"payload.size","successPath":"ok","checks":[{"method":"POST","control":"add","read":"/records?tag=alpha","status":200,"row":{"tag":"alpha","label":"red"}},{"method":"GET","control":"find","read":"/records?tag=gamma","status":200,"row":{"tag":"gamma","label":"blue"}}]}}`
		actions := `{"cases":[{"id":"batch","actions":[{"key":"alpha","actions":[{"op":"fill","selector":"#draft","value":"red"},{"op":"click","selector":"#add"}]},{"key":"gamma","actions":[]}],"restart":{"query":{"input":"#filter","button":"#find","rows":"article","cells":{"tag":"b","label":"i"},"empty":"small"}}}]}`
		_, alt, err := run(t, rename.Replace(seriesServer), rename.Replace(c), rename.Replace(actions))
		if err != nil {
			t.Fatal(err)
		}
		if len(alt.Cases[0].Trace.Phases[1].Reads) != 2 {
			t.Fatal("wrong count")
		}
	})
	t.Run("numeric-key", func(t *testing.T) {
		numeric := strings.NewReplacer("gamma", "12")
		src := strings.Replace(numeric.Replace(seriesServer), "12 blue", "3129 blue", 1)
		if _, _, err := run(t, src, numeric.Replace(seriesCriterion), numeric.Replace(seriesPlan)); err == nil || !strings.Contains(err.Error(), "浏览器实测") {
			t.Fatalf("numeric substring got %v", err)
		}
	})
	for name, sub := range map[string][2]string{
		"cancel-prefix":         {"gamma blue", "gamma99 blue"},
		"delete-prefix":         {">delta<", ">delta99<"},
		"swapped-fields":        {"<strong>delta</strong>，名称：<span>gold", "<strong>gold</strong>，名称：<span>delta"},
		"two-records":           {"gamma blue", "<div>gamma gold</div><div>delta blue</div>"},
		"split-record":          {"<strong>delta</strong>，名称：<span>gold</span>", "<div>delta</div>，名称：<div>gold</div>"},
		"hidden-key":            {"<strong>delta", `<strong style="opacity:0">delta`},
		"clipped-key":           {"<strong>delta", `<strong style="clip-path:inset(100%)">delta`},
		"transformed-key":       {"<strong>delta", `<strong style="text-transform:uppercase">delta`},
		"hidden-field":          {"<span>gold", `<span aria-hidden="true">gold`},
		"hidden-cell":           {"<i>", "<i style=opacity:0>"},
		"hidden-empty":          {"<small>", "<small style=opacity:0>"},
		"page-json-disagree":    {"list,size:list.length", "list:req.headers['sec-fetch-dest']==='empty'?list.map(x=>({...x,label:'stale'})):list,size:list.length"},
		"invalid-json-identity": {"list,size:list.length", "list:list.map(x=>({...x,tag:'mismatch'})),size:list.length"},
		"duplicate-rows":        {"list,size:list.length", "list:list.concat(list),size:list.length*2"},
		"business-error":        {"ok:true,payload", "ok:false,payload"},
		"wrong-total":           {"list,size:list.length", "list,size:99"},
		"write-on-query":        {`const r=await fetch`, `await write("POST","","fake");const r=await fetch`},
		"cancel-write":          {`()=>el("box").close()`, `()=>{el("box").close();write("DELETE","/4")}`},
		"wrong-page":            {`+x.label+`, `+"stale"+`},
		"wrong-query":           {`+el("filter").value`, `+"alpha"`},
	} {
		t.Run(name, func(t *testing.T) {
			src := strings.Replace(seriesServer, sub[0], sub[1], 1)
			if src == seriesServer {
				t.Fatal("unchanged fixture")
			}
			if _, _, err := run(t, src, seriesCriterion, seriesPlan); err == nil || !strings.Contains(err.Error(), "浏览器实测") {
				t.Fatalf("expected browser rejection, got %v", err)
			}
		})
	}
}
