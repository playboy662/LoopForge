import { test } from "vitest";
import assert from "node:assert/strict";
import { projectPickerOptions } from "../src/api.js";

const user = { id: 7 };
const joined = (id) => ({ id, name: id.toUpperCase(), ownerId: 7 });
const unjoined = (id) => ({ id, name: id.toUpperCase(), ownerId: 1 });

test("only visible projects appear in API order", () => {
  const options = projectPickerOptions(
    [joined("a"), unjoined("b"), joined("c"), unjoined("d")],
    user,
    null,
  );
  assert.deepEqual(
    options.map((o) => o.id),
    ["", "a", "c"],
  );
  assert.equal(options[0].label, "个人对话");
});

test("hide unjoined, empty and stale restricted projects, retain viewers", () => {
  const options = projectPickerOptions([
    unjoined("b"), { id: "empty", name: "Empty" },
    { ...joined("legacy"), restricted: true },
    { id: "viewer", name: "Visible", members: [{ userId: 7, role: "viewer" }] }
  ], user, null);
  assert.deepEqual(options.map(o => o.id), ["", "viewer"]);
});

test("only a selected project the user can access is pinned above other options", () => {
  const projects = [joined("a"), unjoined("b"), joined("c")];
  assert.deepEqual(projectPickerOptions(projects, user, null, "c").map(option => option.id), ["c", "", "a"]);
  assert.deepEqual(projectPickerOptions(projects, user, null, "b").map(option => option.id), ["", "a", "c"]);
});

test("platform admins see no unjoined section", () => {
  const options = projectPickerOptions(
    [unjoined("a"), unjoined("b")],
    { ...user, isPlatformAdmin: true },
    null,
  );
  assert.deepEqual(
    options.map((o) => o.id),
    ["", "a", "b"],
  );
  assert.ok(options.every((o) => !o.section && !o.unavailable));
});

test("no projects leaves only personal chat", () => {
  assert.deepEqual(
    projectPickerOptions([], user, null).map((o) => o.id),
    [""],
  );
  assert.deepEqual(
    projectPickerOptions(undefined, user, null).map((o) => o.id),
    [""],
  );
});

test("unjoined or loading returns only personal chat", () => {
  for (const u of [user, null]) {
    assert.deepEqual(projectPickerOptions([unjoined("a"), unjoined("b")], u, null).map(o => o.id), [""]);
  }
});

test("available projects offer binding an unbound session", () => {
  const projects = [joined("a"), unjoined("b")];
  const unbound = projectPickerOptions(projects, user, { id: "s" });
  assert.equal(
    unbound.find((o) => o.id === "a").description,
    "绑定当前会话到此项目",
  );
  assert.equal(unbound.find((o) => o.id === "b"), undefined);
  const bound = projectPickerOptions(projects, user, {
    id: "s",
    projectId: "a",
  });
  assert.equal(bound.find((o) => o.id === "a").description, undefined);
});

test("a bound or shared session says another project opens a new chat", () => {
  const projects = [joined("a"), joined("c")];
  const bound = projectPickerOptions(projects, user, { id: "s", projectId: "a" });
  assert.equal(bound.find((o) => o.id === "c").description, "在此项目新开对话");
  const shared = projectPickerOptions(projects, user, { id: "s", shared: true });
  assert.equal(shared.find((o) => o.id === "a").description, "在此项目新开对话");
  const draft = projectPickerOptions(projects, user, null);
  assert.equal(draft.find((o) => o.id === "c").description, undefined);
});
