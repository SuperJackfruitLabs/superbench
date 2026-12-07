// A stand-in for @xterm/addon-webgl: jsdom has no WebGL, so a test chooses
// whether the addon loads (supported) or throws as it does without WebGL2.
export const webgl = { supported: false, addons: [] as FakeWebglAddon[] };

export class FakeWebglAddon {
  disposed = false;
  private lost: (() => void)[] = [];
  constructor() {
    webgl.addons.push(this);
  }
  activate() {
    if (!webgl.supported) throw new Error('WebGL2 not supported');
  }
  onContextLoss(listener: () => void) {
    this.lost.push(listener);
    return { dispose: () => {} };
  }
  loseContext() {
    for (const l of this.lost) l();
  }
  dispose() {
    this.disposed = true;
  }
}

export const WebglAddon = FakeWebglAddon;
