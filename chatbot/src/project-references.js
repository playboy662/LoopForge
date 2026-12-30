// Only draft references are filtered. Stored conversation text and history
// remain intact, while each new send must use the currently selected project.
export function projectDraftReferences(references = [], projectId = "") {
  return references.filter(ref => ref.type !== "issue" ||
    (projectId && ref.projectId === projectId));
}
