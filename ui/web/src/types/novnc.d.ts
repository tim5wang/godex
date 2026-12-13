// @novnc/novnc ships no type declarations (its package.json points straight at
// core/rfb.js), so the viewer would otherwise be `any` — and the read-only switch
// this panel depends on (`viewOnly`) would lose its one compile-time guard.
declare module "@novnc/novnc" {
  export interface RFBCredentials {
    username?: string;
    password?: string;
    target?: string;
  }

  export interface RFBOptions {
    /** Sent on the first authentication exchange, so no credentials prompt is needed. */
    credentials?: RFBCredentials;
    /** true asks the server to keep other viewers connected (RFB ClientInit shared flag). */
    shared?: boolean;
    wsProtocols?: string[];
    repeaterID?: string;
  }

  /**
   * Subset of the noVNC RFB API this project uses. Deliberately small: a wider
   * surface (sendKey/sendCtrlAltDel/clipboard) is exactly what a read-only viewer
   * must NOT call, so those methods are left out on purpose.
   */
  export default class RFB extends EventTarget {
    constructor(target: HTMLElement, urlOrChannel: string | WebSocket | RTCDataChannel, options?: RFBOptions);
    /** True drops every pointer/keyboard event instead of encoding it. */
    viewOnly: boolean;
    /** Disable focus stealing on click (a read-only canvas has nothing to type into). */
    focusOnClick: boolean;
    scaleViewport: boolean;
    clipViewport: boolean;
    resizeSession: boolean;
    disconnect(): void;
  }
}
