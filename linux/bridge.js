(() => {
  "use strict";
  window.gamesyncLinux = true;
  let next = 0;
  const pending = new Map();
  const handlers = new Map();
  const connected = new Promise((resolve) => {
    new QWebChannel(qt.webChannelTransport, (channel) => {
      const host = channel.objects.desktop;
      host.message.connect((raw) => {
        const message = JSON.parse(raw);
        if (message.event) {
          for (const handler of handlers.get(message.event) || []) {
            handler(...(message.args || []));
          }
          return;
        }
        const job = pending.get(message.id);
        if (!job) return;
        pending.delete(message.id);
        if (message.error) job.reject(new Error(message.error));
        else job.resolve(message.result);
      });
      resolve(host);
    });
  });
  const call = async (method, args) => {
    const host = await connected;
    return new Promise((resolve, reject) => {
      const id = ++next;
      pending.set(id, { resolve, reject });
      host.request(JSON.stringify({ id, method, args }));
    });
  };
  const windowAction = (action) => connected.then(host => host.control(action));
  window.gamesyncReportShown = () => windowAction("report-shown");
  window.gamesyncConfigureSteam = () => call("RestartForSteamSetup", []);
  window.go = { main: { App: new Proxy({}, {
    get: (_, method) => (...args) => call(method, args),
  }) } };
  window.runtime = {
    EventsOn(name, handler) {
      if (!handlers.has(name)) handlers.set(name, new Set());
      handlers.get(name).add(handler);
      return () => handlers.get(name).delete(handler);
    },
    ClipboardSetText: async (value) => (await connected).copy(String(value)),
    WindowIsMaximised: async () => (await connected).maximised(),
    WindowToggleMaximise: () => windowAction("toggle"),
    WindowMinimise: () => windowAction("minimise"),
    WindowHide: () => windowAction("hide"),
  };
  function titleSpace(e) {
    return e.target.closest("#chrome") && !e.target.closest("button, input, a, select, label");
  }
  document.addEventListener("pointerdown", e => {
    if (e.button === 0 && titleSpace(e)) windowAction("move");
  });
  document.addEventListener("dblclick", e => {
    if (titleSpace(e)) windowAction("toggle");
  });
})();
