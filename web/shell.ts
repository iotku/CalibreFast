// The Android app around the page (android/, the Fire TV app), when there is
// one. It puts cfShell on window, on this site's own pages only
// (WebViewCompat.addWebMessageListener, limited to the server's origin and
// the main frame), and the two pass short JSON messages:
//
//   app → page   { type: "button", button, id }   a remote button (tv.ts)
//                { type: "media", command, seconds }
//                                                 Alexa: play, pause, next,
//                                                 previous, or seek by seconds
//   page → app   { type: "ready" }                the page takes buttons (tv.ts)
//                { type: "handled", id }          the button was taken
//                { type: "exit" }                 Back on the home page
//                { type: "media", state, title, author }
//                                                 reading aloud: playing, paused
//                                                 or none (tts-media.ts)
//                { type: "me", name }             who is signed in (nav.ts)
//                { type: "people" }               show "Who's reading?" (nav.ts)
//
// The app's side is android/shell (Shell.kt).
//
// In a browser there is no cfShell and nothing here does anything.

interface CfShell {
    postMessage(message: string): void;
    addEventListener(type: "message", fn: (e: MessageEvent) => void): void;
}
declare global {
    interface Window {
        cfShell?: CfShell;
    }
}

export type ShellMessage = { type: string; [key: string]: unknown };

/** TV mode (tv.ts): set before the first paint by appHead's inline script (sw.go). */
export const onTV = (): boolean => !!document.documentElement?.hasAttribute("data-tv");

/** Whether the page is shown by the app. */
export const inShell = (): boolean => typeof window.cfShell?.postMessage === "function";

/** Whether the app has a "Who's reading?" screen: 1.1 and later. */
export const shellHasPeople = (): boolean => {
    const v = /CalibreFastTV\/(\d+)\.(\d+)/.exec(navigator.userAgent);
    return inShell() && !!v && (Number(v[1]) > 1 || Number(v[2]) >= 1);
};

export function tellShell(message: ShellMessage): void {
    window.cfShell?.postMessage(JSON.stringify(message));
}

/** Messages of one type from the app. */
export function onShell(type: string, fn: (message: ShellMessage) => void): void {
    window.cfShell?.addEventListener("message", (e) => {
        let m: unknown;
        try {
            m = JSON.parse(String(e.data));
        } catch {
            return;
        }
        if (typeof m === "object" && m !== null && (m as ShellMessage).type === type) fn(m as ShellMessage);
    });
}
