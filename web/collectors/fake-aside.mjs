import { readFileSync } from 'node:fs';
import { runFixtureScript } from './fixture-browser.mjs';
import { provider as prime } from '../../collectors/src/prime-video.mjs';

const [command, fileFlag, file, profileFlag, scenario, outputFlag] = process.argv.slice(2);
if (command !== 'repl' || fileFlag !== '--file' || file !== '-' || profileFlag !== '--profile' || outputFlag !== '--json') {
  throw Error('Unexpected fake Aside arguments');
}
const watchlist = {
  populated: { fixture: 'watchlist' },
  empty: { fixture: 'empty' },
  expired: { fixture: 'login', url: 'https://www.amazon.com/ap/signin?returnTo=synthetic' },
  broken: { fixture: 'broken' },
}[scenario];
if (!watchlist) throw Error('Unconfigured fake Aside scenario');

const { frames, actions } = await runFixtureScript(readFileSync(0, 'utf8'), {
  provider: 'prime-video',
  routes: {
    [prime.targets.history]: { fixture: 'watch_history' },
    [prime.targets.watchlist]: watchlist,
  },
});
if (frames.length !== 1 || actions.at(-1)?.[0] !== 'close') {
  throw Error('Collector did not finish with one frame and a closed tab');
}
console.log(JSON.stringify({
  run: { content: [{ type: 'text', text: ['Opened tab', ...frames, 'Closed tab'].join('\n') }], error: null },
}));
