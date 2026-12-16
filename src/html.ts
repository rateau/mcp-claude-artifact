const RUNTIME_RE = /<!-- frame-runtime -->[\s\S]*?<!-- \/frame-runtime -->/;
const COMMENTS_TAG = '<script type="application/json" id="__frame_comments__">';

/**
 * The served copy of index.html can contain the host runtime and a comments
 * trailer. Removing both restores the published source when those markers are
 * intact. Other files are returned unchanged.
 */
export function stripServedPage(html: string): string {
  const withoutRuntime = html.replace(RUNTIME_RE, "");
  const trimmed = withoutRuntime.trimEnd();
  const start = trimmed.lastIndexOf(COMMENTS_TAG);
  if (start === -1 || !trimmed.endsWith("</script>")) return withoutRuntime;
  const payload = trimmed.slice(start + COMMENTS_TAG.length, -"</script>".length);
  try {
    const parsed = JSON.parse(payload) as unknown;
    if (!parsed || typeof parsed !== "object" || !("mac" in parsed)) return withoutRuntime;
  } catch {
    return withoutRuntime;
  }
  const head = trimmed.slice(0, start);
  return head.endsWith("\n") ? head.slice(0, -1) : head;
}
