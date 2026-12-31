// Wails authorizes a bridge message by the address of the main page on Linux,
// and WebKitGTK hands the bridge to every frame, sandboxed or not. A script in
// an embedded frame could therefore call any bound Go method. macOS and Windows
// check the frame that sent the message, so only they may run embedded scripts.
export function embeddedScriptsAllowed(platform: string = navigator.platform): boolean {
  return /^(mac|win)/i.test(platform)
}

export function frameSandbox(tokens: string, platform: string = navigator.platform): string {
  if (embeddedScriptsAllowed(platform)) return tokens
  return tokens.split(/\s+/).filter((token) => token && token !== 'allow-scripts').join(' ')
}
