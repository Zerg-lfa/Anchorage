package ui

import "testing"

func TestPageNavDefersSummary(t *testing.T) {
	got := runNode(t, jsDecls(t, "preloadNav", "parseHash")+`
const assert=require("node:assert/strict");
const gated=()=>false;
let requests=[];
async function loadNav(){requests.push('full')}
async function loadProjectNav(ctx,deferCounts){requests.push(deferCounts?'projects':'full')}
async function main(){
 for(const h of ['#/search?q=pkg','#/packages/python','#/projects/demo/packages'])await preloadNav(h);
 await preloadNav('#/packages/repos');
 await preloadNav('#/packages');
 await preloadNav('#/admin/users');
 assert.deepEqual(requests,['projects','projects','projects','full']);
 process.stdout.write('ok')
}
main().catch(e=>{console.error(e);process.exitCode=1});
`)
	if got != "ok" {
		t.Fatal(got)
	}
}

func TestSystemRendersBeforeHealth(t *testing.T) {
	runNode(t, jsDecls(t, "viewSystem")+`
 const assert=require('node:assert/strict');
 let resolve, displayed,sessionGeneration=1;
 const pending=new Promise(done=>{resolve=done});
 const api=(method,path)=>path.endsWith('/scanners')?pending:Promise.resolve({version:'test',formats:[]});
 const state={groups:[]}, chip=x=>x, badge=x=>x, loading=()=>null, pageHead=x=>x;
 const h=(tag,attrs,...children)=>({tag,attrs,children,append(x){this.children.push(x)}});
 const clear=x=>{x.children=[];return x};
 const ctx={alive:()=>true,render(...els){displayed=els}};
 (async()=>{
 await viewSystem(ctx);
 assert.match(JSON.stringify(displayed),/test/);
 resolve({scanners:[{name:'scanner-a',available:true}]});
 await pending;
 assert.match(JSON.stringify(displayed),/scanner-a/);
 })().catch(e=>{console.error(e);process.exitCode=1});
`)
}

func TestPagedRows(t *testing.T) {
	runNode(t, jsDecls(t, "pagedRows")+`
 const assert=require('node:assert/strict');
 const h=()=>({children:[],append(x){this.children.push(x)}});
 const clear=x=>{x.children=[];return x};
 const pager=(page,pages,total,go)=>({page,pages,total,go});
 const items=Array.from({length:103},(_,i)=>i);
 const r=pagedRows(items,(v,i)=>[v,i],102);
 assert.deepEqual(r.body.children,[[100,100],[101,101],[102,102]]);
 r.controls.children[0].go(1);
 assert.equal(r.body.children.length,50);
 assert.deepEqual(r.body.children[49],[49,49]);
 assert.equal(pagedRows([],()=>0).controls,null);
`)
}
