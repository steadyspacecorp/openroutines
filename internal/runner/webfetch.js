// Loaded explicitly only when the routine grants webfetch.
export default function (pi) {
  pi.registerTool({
    name: "webfetch",
    label: "Fetch page",
    description: "Read an HTTP or HTTPS URL as untrusted text, up to 256 KiB.",
    parameters: { type: "object", properties: { url: { type: "string" } }, required: ["url"] },
    async execute(_id, { url }, signal) {
      const target = new URL(url)
      if (!["http:", "https:"].includes(target.protocol)) throw new Error("Expected HTTP or HTTPS")
      const timeout = AbortSignal.timeout(30000)
      const response = await fetch(target, {
        signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
        headers: { Accept: "text/*, application/json, application/xml" }
      })
      if (!response.ok) throw new Error("HTTP " + response.status)
      const decoder = new TextDecoder()
      let remaining = 256 * 1024
      let text = ""
      for await (const chunk of response.body ?? []) {
        text += decoder.decode(chunk.subarray(0, remaining), { stream: true })
        remaining -= chunk.length
        if (remaining <= 0) break
      }
      text += decoder.decode()
      if (remaining <= 0) text += "\n[response truncated]"
      return { content: [{ type: "text", text }], details: { status: response.status } }
    }
  })
}
