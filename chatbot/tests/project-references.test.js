import { expect, test } from "vitest";
import { projectDraftReferences } from "../src/project-references.js";

test("draft restoration, project switching and clearing retain text-independent references only within the selected project", () => {
  const refs = [{type:"issue",id:"a",projectId:"one"},{type:"issue",id:"b",projectId:"two"},{type:"issue",id:"legacy"},{type:"repository",id:"repo"}];
  expect(projectDraftReferences(refs,"one").map(x=>x.id)).toEqual(["a","repo"]);
  expect(projectDraftReferences(refs,"two").map(x=>x.id)).toEqual(["b","repo"]);
  expect(projectDraftReferences(refs,"").map(x=>x.id)).toEqual(["repo"]);
  expect(refs).toHaveLength(4);
});
