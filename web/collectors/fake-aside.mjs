import { readFileSync } from 'node:fs';
import { runFixtureScript } from './fixture-browser.mjs';
import { provider as prime } from '../../collectors/src/prime-video.mjs';
import { provider as hbo } from '../../collectors/src/hbo-max.mjs';
import { provider as viki } from '../../collectors/src/rakuten-viki.mjs';

const [command, fileFlag, file, profileFlag, scenario, outputFlag] = process.argv.slice(2);
if (command !== 'repl' || fileFlag !== '--file' || file !== '-' || profileFlag !== '--profile' || outputFlag !== '--json') {
  throw Error('Unexpected fake Aside arguments');
}
const primeWatchlists = {
  populated: { fixture: 'watchlist' },
  empty: { fixture: 'empty' },
  expired: { fixture: 'login', url: 'https://www.amazon.com/ap/signin?returnTo=synthetic' },
  broken: { fixture: 'broken' },
};
const hboWatchlists = { 'hbo-populated': { fixture: 'watchlist' }, 'hbo-empty': { fixture: 'my_stuff_empty' } };
const vikiScenarios = {
  'viki-populated': {
    [viki.targets.watchlist]: { fixture: 'watchlist' },
    [viki.targets.progress]: { fixture: 'continue_watching' },
  },
  'viki-expired': {
    [viki.targets.watchlist]: { fixture: 'login' },
    [viki.targets.progress]: { fixture: 'login' },
  },
};
const watchlist = primeWatchlists[scenario] || hboWatchlists[scenario];
if (!watchlist && !vikiScenarios[scenario]) throw Error('Unconfigured fake Aside scenario');

const fixture = vikiScenarios[scenario] ? {
  provider: 'rakuten-viki',
  routes: vikiScenarios[scenario],
} : hboWatchlists[scenario] ? {
  provider: 'hbo-max',
  routes: {
    [hbo.home]: { fixture: 'continue_watching' },
    [hbo.targets.watchlist]: watchlist,
  },
} : {
  provider: 'prime-video',
  routes: {
    [prime.targets.history]: { fixture: 'watch_history' },
    [prime.targets.watchlist]: watchlist,
  },
};
const { frames, actions } = await runFixtureScript(readFileSync(0, 'utf8'), fixture);
if (frames.length !== 1 || actions.at(-1)?.[0] !== 'close') {
  throw Error('Collector did not finish with one frame and a closed tab');
}
console.log(JSON.stringify({
  run: { content: [{ type: 'text', text: ['Opened tab', ...frames, 'Closed tab'].join('\n') }], error: null },
}));
