const statusBox = document.getElementById("shell-status")
const notice = document.getElementById("notice")
const frame = document.getElementById("panel-frame")
const retryBtn = document.getElementById("retry")
retryBtn.onclick = () => location.reload()

const ENDPOINT_RE = /^http:\/\/127\.0\.0\.1:\d+\/#([a-f0-9]{64})$/
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "wails.localhost"])

function parseServiceBase(raw) {
  if (typeof raw !== "string" || !raw.trim()) return ""
  try {
    const url = new URL(raw.trim(), location.href)
    if (url.protocol !== "http:" && url.protocol !== "https:") return ""
    url.hash = ""
    return url.href
  } catch {
    return ""
  }
}

function loadEndpointOnce() {
  globalThis.familyPanel = ""
  return new Promise(resolve => {
    const script = document.createElement("script")
    const finish = () => {
      script.onload = null
      script.onerror = null
      script.remove()
      resolve()
    }
    script.src = `endpoint.js?time=${Date.now()}`
    script.onload = finish
    script.onerror = finish
    document.head.appendChild(script)
  })
}

magpie.ready.then(async initialTheme => {
  let latestTheme = initialTheme || magpie.theme || null
  let latestVisible = magpie.visible !== false
  let panelOrigin = ""
  let frameMounted = false

  const postToPanel = payload => {
    if (!frameMounted || !frame.contentWindow) return
    const targetOrigin = window.origin === "null" ? "*" : panelOrigin
    if (!targetOrigin) return
    frame.contentWindow.postMessage({ familyBridge: 1, ...payload }, targetOrigin)
  }

  const syncStateToPanel = () => {
    if (latestTheme) postToPanel({ type: "theme", theme: latestTheme })
    postToPanel({ type: "visibility", visible: latestVisible })
  }

  magpie.onTheme(theme => {
    latestTheme = theme
    postToPanel({ type: "theme", theme })
  })

  magpie.onVisibility(visible => {
    latestVisible = visible !== false
    postToPanel({ type: "visibility", visible: latestVisible })
  })

  window.addEventListener("message", event => {
    if (!frameMounted || event.source !== frame.contentWindow) return
    if (event.origin !== "null" && event.origin !== panelOrigin) return
    const msg = event.data
    if (!msg || typeof msg !== "object" || msg.familyBridge !== 1) return
    if (msg.type === "ready") {
      syncStateToPanel()
      return
    }
    if (msg.type === "error") {
      const message = typeof msg.message === "string" && msg.message.trim()
        ? msg.message.trim()
        : "The page hit an error"
      Promise.reject(new Error(message))
    }
  })

  const serviceBase = parseServiceBase(magpie.service)
  if (!serviceBase && !LOOPBACK_HOSTS.has(location.hostname)) {
    notice.textContent = "请在本机 Windows 版 Magpie 打开家庭组。"
    return
  }

  for (let attempt = 0; attempt < 12; attempt++) {
    await loadEndpointOnce()
    const rawEndpoint = typeof globalThis.familyPanel === "string" ? globalThis.familyPanel : ""
    const match = ENDPOINT_RE.exec(rawEndpoint)
    if (match) {
      const panelUrl = serviceBase ? `${serviceBase}#${match[1]}` : rawEndpoint
      try {
        panelOrigin = new URL(panelUrl, location.href).origin
      } catch {
        notice.textContent = "插件地址无效，请重试。"
        return
      }
      frameMounted = true
      frame.onload = syncStateToPanel
      frame.src = panelUrl
      frame.hidden = false
      statusBox.hidden = true
      return
    }
    await new Promise(resolve => setTimeout(resolve, 750))
  }
  notice.textContent = "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
})
