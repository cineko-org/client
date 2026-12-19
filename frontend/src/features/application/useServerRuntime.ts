import { useCallback, useEffect, useState } from 'react';
import { logClientEvent } from '../../api/client';
import { browserViewPath, isServerRuntime, readServerInfo, type ServerInfo } from '../../api/server';

// A named window keeps one remote-browser tab instead of opening a new one per click.
const browserViewWindow = 'cineko-browser-view';

function showBrowserView() {
  window.open(browserViewPath, browserViewWindow);
}

/** Reads the server build's runtime state. It stays inactive in the desktop build. */
export function useServerRuntime() {
  const active = isServerRuntime();
  const [info, setInfo] = useState<ServerInfo | null>(null);

  const reload = useCallback(async () => {
    if (!active) return;
    try {
      setInfo(await readServerInfo());
    } catch (error) {
      logClientEvent('warn', 'application.server_info.read.failed', {
        scenario: 'application_state', operation: 'read_server_info', error: String(error),
      });
    }
  }, [active]);

  useEffect(() => {
    let mounted = true;
    queueMicrotask(() => { if (mounted) void reload(); });
    return () => { mounted = false; };
  }, [reload]);

  return {
    active,
    bookingEgress: info?.bookingEgress,
    reload,
    // Must run inside the click that asks for it, or the browser blocks the new tab.
    openBrowserView: info?.browserView ? showBrowserView : undefined,
  };
}
