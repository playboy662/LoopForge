// Shared by the classic approval page and the React run reminder.
// Formatting never changes the stored issue, node or approval record.
globalThis.LoopForgeApprovalTitles = (() => {
  const text = value => typeof value === 'string' ? value.trim() : '';
  function format(issueTitle, nodeName, fallback) {
    const issue = text(issueTitle), node = text(nodeName);
    if (!issue || !node) return issue || node || text(fallback);
    if (node === issue || node.startsWith(issue + '.')) return node;
    if (issue.endsWith('.' + node)) return issue;
    return issue + '.' + node;
  }
  function issueTitle(run) {
    if (run?.approvalOnly) return '';
    const source = run?.sourceTarget, context = run?.executionContext;
    // The linked requirement is independent of the initiating conversation.
    // Its current authorization is authoritative even when a list is cached.
    if (run?.issueTarget) {
      const issue = run.issueTarget;
      if (source?.status !== 'available' ||
          issue.status !== 'available' || issue.kind !== 'issue' ||
          !context?.issueId || issue.id !== context.issueId ||
          !context?.projectId || issue.projectId !== context.projectId ||
          (source.projectId && source.projectId !== context.projectId) ||
          (source.kind === 'issue' && source.id !== issue.id)) return '';
      const title = text(issue.title);
      return title === issue.id ? '' : title;
    }
    // A conversation title is not an issue title. Unavailable sources must
    // not reveal cached identity, and a different issue/project cannot win.
    if (source?.status !== 'available' || source.kind !== 'issue' || !source.id ||
        (context?.issueId && source.id !== context.issueId) ||
        !context?.projectId || source.projectId !== context.projectId) return '';
    const title = text(source.title);
    return title === source.id ? '' : title;
  }
  return {format, issueTitle};
})();
