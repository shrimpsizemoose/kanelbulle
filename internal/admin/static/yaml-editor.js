document.addEventListener("keydown", (event) => {
  const editor = event.target;
  if (!(editor instanceof HTMLTextAreaElement) || editor.id !== "course-yaml" || editor.readOnly || event.isComposing) return;
  if (event.key === "Escape") {
    editor.dataset.releaseTab = "1";
    return;
  }
  const releaseTab = editor.dataset.releaseTab;
  delete editor.dataset.releaseTab;
  if (event.ctrlKey || event.metaKey || event.altKey || (event.key === "Tab" && releaseTab)) return;
  if (event.key !== "Enter" && event.key !== "Tab") return;

  event.preventDefault();
  const { value, selectionStart: start, selectionEnd: end, selectionDirection: direction } = editor;
  const lineStart = start === 0 ? 0 : value.lastIndexOf("\n", start - 1) + 1;
  const scrollTop = editor.scrollTop;

  if (event.key === "Enter") {
    const indent = value.slice(lineStart, start).match(/^[ \t]*/)[0];
    editor.setRangeText("\n" + indent, start, end, "end");
  } else if (start === end && !event.shiftKey) {
    editor.setRangeText("  ", start, end, "end");
  } else {
    // A selection ending at the next line's start does not include that line.
    const last = end > start && value[end - 1] === "\n" ? end - 1 : end;
    const newline = value.indexOf("\n", last);
    const lineEnd = newline === -1 ? value.length : newline;
    const lines = value.slice(lineStart, lineEnd).split("\n");
    let position = lineStart;
    const edits = lines.map((line) => {
      const remove = event.shiftKey ? line.match(/^(?: {1,2}|\t)/)?.[0].length || 0 : 0;
      const edit = { position, remove, insert: event.shiftKey ? "" : "  " };
      position += line.length + 1;
      return edit;
    });
    const moved = (offset) => offset + edits.reduce((delta, edit) => {
      if (offset < edit.position) return delta;
      return delta + edit.insert.length - Math.min(edit.remove, offset - edit.position);
    }, 0);
    const replacement = lines.map((line, i) => edits[i].insert + line.slice(edits[i].remove)).join("\n");
    editor.setRangeText(replacement, lineStart, lineEnd, "preserve");
    editor.setSelectionRange(moved(start), moved(end), direction);
  }
  editor.scrollTop = scrollTop;
  editor.dispatchEvent(new Event("input", { bubbles: true }));
});
