import ElementPlus from 'element-plus'

/**
 * Mount options that render a dialog in place. The drop-downs are left out: with their teleport stubbed too, happy-dom
 * keeps every select updating itself forever.
 */
export const dialogGlobal = {
  plugins: [ElementPlus],
  stubs: { teleport: true, transition: true, ElSelect: { template: '<div />' } }
}
