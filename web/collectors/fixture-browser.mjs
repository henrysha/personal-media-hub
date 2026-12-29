import { readFileSync } from 'node:fs';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import { JSDOM } from 'jsdom';

export function fixtureDOM(provider, fixture, url) {
  const html = readFileSync(new URL('../../testdata/collectors/' + provider + '/' + fixture + '.html', import.meta.url), 'utf8');
  return new JSDOM(html, { url, runScripts: 'outside-only' });
}

// Execute the exact reviewed script, with the same preamble and Aside globals.
// No browser, filesystem API, network, process, or module loader is exposed
// to the script. Navigation and clicks can only load configured fixtures.
export async function runFixtureScript(source, scenario) {
  const frames = [];
  const actions = [];
  let dom, url, route, inspected;
  function load(target) {
    route = scenario.routes[target];
    if (!route) throw Error('Unconfigured fixture URL: ' + target);
    dom?.window.close();
    url = route.url || target;
    dom = fixtureDOM(scenario.provider, route.fixture, url);
    route.prepare?.(dom.window.document, dom.window);
    inspected = false;
  }
  const tab = {
    url: () => url,
    goto(target) {
      actions.push(['goto', target]);
      const next = scenario.routes[target];
      if (next?.gotoErrors?.length) {
        const err = next.gotoErrors.shift();
        throw err instanceof Error ? err : new Error(String(err));
      }
      load(target);
    },
    evaluate(fn, arg) {
      if (route.hang) return new Promise(() => {});
      if (route.evaluateErrors?.length) {
        const err = route.evaluateErrors.shift();
        throw err instanceof Error ? err : new Error(String(err));
      }
      // Like Playwright, serialize the function into the page realm.
      route.beforeInspect?.(dom.window.document, now, (nextURL) => {
        url = nextURL;
        dom.reconfigure({ url: nextURL });
      });
      const { document } = dom.window;
      let clickedIndex = -1;
      const captureClick = (event) => {
        const elements = [...document.querySelectorAll(arg.profileOptions)];
        clickedIndex = elements.indexOf(event.target);
        event.preventDefault();
      };
      if (arg.profileSelection) document.addEventListener('click', captureClick);
      dom.window.arg = arg;
      const result = dom.window.eval('(' + fn.toString() + ')(arg)');
      if (arg.profileSelection) document.removeEventListener('click', captureClick);
      if (!inspected) {
        inspected = true;
        route.afterFirstInspect?.(document);
      }
      if (clickedIndex !== -1) act('click', arg.profileOptions, clickedIndex);
      return result;
    },
    locator(selector) {
      const locate = (index) => ({
        async isVisible() { return !!dom.window.document.querySelectorAll(selector)[index]; },
        async click() { act('click', selector, index); },
        async scrollIntoViewIfNeeded() { act('scroll', selector, index); },
      });
      return { ...locate(0), first: () => locate(0), nth: locate };
    },
  };
  function act(kind, selector, index) {
    actions.push([kind, selector, index]);
    const target = route.actions?.find((action) => action.selector === selector && action.index === index)?.target;
    if (!target) throw Error('Unconfigured fixture action: ' + selector);
    load(target);
  }
  let now = 0;
  try {
    await runInNewContext('(async () => {\n' + source + '\n})()', {
      Buffer, URL, setTimeout, clearTimeout,
      Date: class extends Date { static now() { return now; } },
      console: { log: (line) => frames.push(line) },
      async sleep(ms) { now += ms; },
      async openTab(target) {
        actions.push(['open', target]);
        if (target !== 'about:blank') throw Error('Expected a new blank tab');
        return tab;
      },
      async closeTab(toClose) {
        if (toClose !== tab) throw Error('Closed the wrong tab');
        actions.push(['close']);
      },
    });
  } finally {
    dom?.window.close();
  }
  return { frames, actions, elapsed: now };
}

export function asidePreamble(input) {
  const encoded = Buffer.from(JSON.stringify(input)).toString('base64');
  return 'const MEDIAHUB_COLLECT_INPUT_B64 = "' + encoded + '";\n' +
    'const COLLECT_INPUT = JSON.parse(Buffer.from(MEDIAHUB_COLLECT_INPUT_B64, "base64").toString("utf8"));\n';
}
