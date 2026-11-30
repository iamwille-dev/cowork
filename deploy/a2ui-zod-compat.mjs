import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

// These A2UI packages use Zod 3 schema internals. Use the compatibility entry
// point from the installed Zod package while Cowork and its API keep Zod 4.
for (const directory of ['@a2ui/web_core/src', '@copilotkit/a2ui-renderer/dist']) {
  const root = new URL(`../node_modules/${directory}/`, import.meta.url);
  for (const entry of readdirSync(root, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile() || !/\.(?:[cm]?js|[cm]?ts)$/.test(entry.name)) continue;

    const file = join(entry.parentPath, entry.name);
    const source = readFileSync(file, 'utf8');
    const updated = source.replace(/(\bfrom\s+|\brequire\(\s*)(['"])zod\2/g, '$1$2zod/v3$2');
    if (updated !== source) writeFileSync(file, updated);
  }
}
