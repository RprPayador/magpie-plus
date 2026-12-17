const notice = document.getElementById("notice")
document.getElementById("retry").onclick = () => location.reload()
magpie.ready.then(async () => {
  if (!["127.0.0.1", "localhost", "wails.localhost"].includes(location.hostname)) {
    notice.textContent = "请在本机 Windows 版 Magpie 打开家庭组。"
    return
  }
  for (let attempt = 0; attempt < 12; attempt++) {
    await new Promise(resolve => {
      const script = document.createElement("script")
      script.src = `endpoint.js?time=${Date.now()}`
      script.onload = script.onerror = resolve
      document.head.appendChild(script)
    })
    if (/^http:\/\/127\.0\.0\.1:\d+\/#[a-f0-9]{64}$/.test(globalThis.familyPanel)) {
      location.replace(globalThis.familyPanel)
      return
    }
    await new Promise(resolve => setTimeout(resolve, 750))
  }
  notice.textContent = "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
})
