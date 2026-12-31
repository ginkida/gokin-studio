import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import test from 'node:test'

import { embeddedScriptsAllowed, frameSandbox } from './frameSandbox.ts'

test('embedded frames run scripts only where the bridge checks the calling frame', () => {
  for (const platform of ['MacIntel', 'Win32']) {
    assert.equal(embeddedScriptsAllowed(platform), true)
    assert.equal(frameSandbox('allow-scripts allow-forms', platform), 'allow-scripts allow-forms')
  }
  for (const platform of ['Linux x86_64', 'Linux aarch64', '']) {
    assert.equal(embeddedScriptsAllowed(platform), false)
    assert.equal(frameSandbox('allow-scripts', platform), '')
    assert.equal(frameSandbox('allow-scripts allow-forms', platform), 'allow-forms')
  }
})

test('every iframe takes its script permission from frameSandbox', () => {
  const components = new URL('../components/', import.meta.url)
  let frames = 0
  for (const name of readdirSync(components, { recursive: true }) as string[]) {
    if (!name.endsWith('.tsx')) continue
    const source = readFileSync(new URL(name, components), 'utf8')
    for (const [frame] of source.matchAll(/<iframe\b[\s\S]*?\/>/g)) {
      frames++
      // The external browser serves pages with a nonce-only script policy on
      // these platforms, so page scripts never run there.
      if (frame.includes('externalFrameRef')) continue
      assert.match(frame, /sandbox=\{frameSandbox\(/, name)
    }
  }
  assert.equal(frames, 5)
})
