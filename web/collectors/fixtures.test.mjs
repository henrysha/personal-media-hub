import { readFileSync } from 'node:fs';
import { URL } from 'node:url';
import { JSDOM } from 'jsdom';
import { describe, expect, it } from 'vitest';
import { asidePreamble, fixtureDOM, runFixtureScript } from './fixture-browser.mjs';
import { collectionResult } from '../../collectors/src/result.mjs';
import * as netflix from '../../collectors/src/netflix.mjs';
import * as prime from '../../collectors/src/prime-video.mjs';
import * as disney from '../../collectors/src/disney-plus.mjs';
import * as hbo from '../../collectors/src/hbo-max.mjs';
import * as apple from '../../collectors/src/apple-tv.mjs';
import * as viki from '../../collectors/src/rakuten-viki.mjs';

const now = '2026-12-03T12:00:00.000Z';
const modules = {
  netflix, 'prime-video': prime, 'disney-plus': disney, 'hbo-max': hbo, 'apple-tv': apple, 'rakuten-viki': viki,
};
const normal = [
  ['netflix', 'history', 'viewing_activity', 3, 'partial', { watched_date: '2025-01-15', external_episode_id: '90000101' }],
  ['netflix', 'progress', 'my_netflix', 2, 'complete', { external_title_id: '90000001' }],
  ['netflix', 'watchlist', 'my_netflix', 2, 'partial', { external_item_key: '90000003' }],
  ['prime-video', 'history', 'watch_history', 3, 'complete', { watched_date: '2025-01-15', external_event_key: '2025-01-15:amzn1.dv.gti.00000000-0000-4000-8000-000000000001:0' }],
  ['prime-video', 'watchlist', 'watchlist', 1, 'partial', { external_item_key: 'B00SAMPLE01' }],
  ['disney-plus', 'progress', 'continue_watching', 1, 'complete', { progress_percent: 42, remaining_seconds: 1320, external_episode_id: '00000000-0000-4000-8000-000000000101' }],
  ['disney-plus', 'watchlist', 'watchlist', 3, 'partial', { title: '샘플 판타지 시리즈' }],
  ['hbo-max', 'progress', 'continue_watching', 1, 'complete', { title: 'Sample Comedy Series', season_number: 1, episode_number: 2 }],
  ['hbo-max', 'watchlist', 'watchlist', 1, 'partial', { title: 'Synthetic Saved Series' }],
  ['apple-tv', 'progress', 'continue_watching', 2, 'complete', { remaining_seconds: 1680, external_episode_id: 'umc.cmc.sampleep000000000001', season_number: 1, episode_number: 2 }],
  ['apple-tv', 'watchlist', 'continue_watching', 1, 'partial', { title: 'Sample Thriller' }],
  ['rakuten-viki', 'progress', 'continue_watching', 2, 'complete', { title: 'Synthetic Harbor Romance', external_title_id: '90001c', external_episode_id: '900101v', season_number: 1, episode_number: 3, progress_percent: 45, remaining_seconds: 1440 }],
  ['rakuten-viki', 'watchlist', 'watchlist', 2, 'partial', { title: 'Synthetic Harbor Romance', external_title_id: '90001c', external_item_key: '90001c' }],
];
const actualURL = (id, capability) => id === 'netflix' && capability === 'history' ?
  'https://www.netflix.com/settings/viewed' : id === 'disney-plus' ?
    modules[id].provider.targets[capability].replace('.com/', '.com/ko-kr/') :
    modules[id].provider.targets[capability];

function parse(id, capability, fixture, options = {}) {
  const { provider, inspectPage } = modules[id];
  const url = options.url || actualURL(id, capability);
  const input = { capability, max_items: 500, ...options.input };
  const dom = fixtureDOM(id, fixture, url);
  try {
    dom.window.arg = { capability, profileName: input.profileName, profileOptions: provider.profileOptions };
    const snapshot = dom.window.eval('(' + inspectPage.toString() + ')(arg)');
    return collectionResult(snapshot, input, url, provider.home, now);
  } finally {
    dom.window.close();
  }
}

describe('provider parsers', () => {
  it('accepts canonically equivalent selected Netflix roster and avatar labels with different case', () => {
    const { inspectPage, provider } = netflix;
    const url = provider.targets.watchlist;
    const dom = fixtureDOM('netflix', 'my_netflix_ko', url);
    try {
      const { document } = dom.window;
      document.querySelector(provider.profileMenu + ' img').alt = '테스트 A';
      document.querySelector('[aria-current="true"]').textContent = '  테스트 a  '.normalize('NFD');
      dom.window.arg = { capability: 'watchlist', profileOptions: provider.profileOptions };
      const snapshot = dom.window.eval('(' + inspectPage.toString() + ')(arg)');
      const input = { capability: 'watchlist', target_profile_name: '테스트 A' };
      expect(collectionResult(snapshot, input, url, url, now)).toMatchObject({
        status: 'partial',
        provider_profile: { external_profile_key: 'id:PROFILE_KO_GUID', display_name: '테스트 A' },
        records: [expect.objectContaining({ external_item_key: '90000012' })],
      });
    } finally {
      dom.window.close();
    }
  });

  it.each(normal)('%s %s normalizes %s', (id, capability, fixture, count, status, first) => {
    const result = parse(id, capability, fixture);
    expect(result.status).toBe(status);
    expect(result.records).toHaveLength(count);
    expect(result.records[0]).toMatchObject(first);
    expect(result.assertion).toEqual({
      authenticated_marker_seen: true, empty_state_sentinel_seen: false,
      observed_url: actualURL(id, capability).split('?')[0],
    });
    expect(result.provider_profile.external_profile_key).toBe(id === 'netflix' ? 'id:PROFILE_A_GUID' : 'name:Profile A');
  });

  describe.each(Object.keys(modules))('%s', (id) => {
    it('fails closed on unsigned pages and strips query parameters', () => {
      const url = new URL(id === 'prime-video' ? '/ap/signin' : '/login', modules[id].provider.home);
      const result = parse(id, 'watchlist', 'login', { url: url.href + '?returnTo=synthetic' });
      expect(result).toMatchObject({
        status: 'auth_required', records: [],
        assertion: { authenticated_marker_seen: false, empty_state_sentinel_seen: false, observed_url: url.href },
      });
    });

    it('rejects selector drift even when signed in', () => {
      expect(parse(id, 'watchlist', 'broken')).toMatchObject({
        status: 'failed', records: [], warnings: ['provider_selectors_changed'],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: false },
      });
    });

    it('allows empty watchlists only with the verified HBO Max sentinel', () => {
      const hbo = id === 'hbo-max';
      expect(parse(id, 'watchlist', hbo ? 'my_stuff_empty' : 'empty')).toMatchObject({
        status: hbo ? 'partial' : 'failed', records: [],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: hbo },
        warnings: [hbo ? 'unverified_profile_identity' : 'empty_dom_circuit_breaker'],
      });
    });
  });

  it("keeps the HBO Max empty watchlist authoritative when a durable ID is observed", () => {
    const url = actualURL("hbo-max", "watchlist");
    const dom = fixtureDOM("hbo-max", "my_stuff_empty", url);
    try {
      dom.window.document.querySelector("[data-testid=profile_button]").setAttribute("data-profile-id", "fixture-profile-id");
      dom.window.arg = { capability: "watchlist", profileOptions: hbo.provider.profileOptions };
      const page = dom.window.eval("(" + hbo.inspectPage.toString() + ")(arg)");
      expect(collectionResult(page, { capability: "watchlist" }, url, url, now)).toMatchObject({
        status: "complete", records: [],
        provider_profile: { external_profile_key: "id:fixture-profile-id" },
        assertion: { empty_state_sentinel_seen: true },
      });
    } finally {
      dom.window.close();
    }
  });

  it("marks a recent-history snapshot at the 500-row limit partial even without a pagination control", () => {
    const rows = Array.from({ length: 500 }, (_, i) => ({
      title: "Synthetic title", external_event_key: "event-" + i, watched_date: "2025-01-15",
    }));
    const input = { capability: "history", max_items: 500 };
    const page = { authenticated: true, profile: "Profile A", rows };
    const url = actualURL("prime-video", "history");
    expect(collectionResult(page, input, url, url, now)).toMatchObject({
      status: "partial", warnings: ["recent_history_cap_reached"],
    });
    expect(collectionResult(page, input, url, url, now).records).toHaveLength(500);
    expect(collectionResult({ ...page, rows: rows.slice(1) }, input, url, url, now).status).toBe("complete");
  });

  it("rejects a durable profile ID mismatch even when the display name matches", () => {
    expect(parse("netflix", "watchlist", "my_netflix", {
      input: { profileName: "Profile A", provider_profile_key: "id:PROFILE_B_GUID" },
    })).toMatchObject({ status: "failed", records: [], warnings: ["profile_identity_mismatch"] });
  });

  it('bounds observations and rejects a different active profile', () => {
    expect(parse('prime-video', 'history', 'watch_history', { input: { max_items: 1 } })).toMatchObject({
      status: 'partial', records: [expect.objectContaining({ watched_date: '2025-01-15' })],
    });
    expect(parse('netflix', 'watchlist', 'my_netflix', { input: { profileName: 'Profile B' } }))
      .toMatchObject({ status: 'failed', warnings: ['provider_profile_unverified'], records: [] });
  });

  it('extracts durable profile identity from Apple TV popover menu when avatar has no alt text', () => {
    const result = parse('apple-tv', 'progress', 'continue_watching_popover_profile');
    expect(result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
      records: [expect.objectContaining({ remaining_seconds: 1680, season_number: 1, episode_number: 2 })],
    });
    expect(parse('apple-tv', 'watchlist', 'continue_watching_popover_profile')).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
      records: [expect.objectContaining({ title: 'Sample Thriller' })],
    });
    // Legacy name-only key upgrades cleanly to durable id when display name matches, and fails closed on mismatch.
    expect(parse('apple-tv', 'progress', 'continue_watching_popover_profile', {
      input: { provider_profile_key: 'name:Profile A', profileName: 'Profile A' },
    })).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
    });
    expect(parse('apple-tv', 'progress', 'continue_watching_popover_profile', {
      input: { provider_profile_key: 'name:Profile B', profileName: 'Profile B' },
    })).toMatchObject({ status: 'failed', warnings: ['provider_profile_unverified'], records: [] });
    expect(parse('apple-tv', 'progress', 'continue_watching_popover_profile', {
      input: { provider_profile_key: 'id:00000000000000000000000000000099', profileName: 'Profile A' },
    })).toMatchObject({ status: 'failed', warnings: ['profile_identity_mismatch'], records: [] });
  });

  it('fails closed on Apple TV when active-profile evidence is missing, arbitrary, ambiguous, or disagrees with avatar', () => {
    const url = actualURL('apple-tv', 'progress');
    const evalDOM = (mutate) => {
      const dom = fixtureDOM('apple-tv', 'continue_watching_popover_profile', url);
      try {
        mutate(dom.window.document);
        dom.window.arg = { capability: 'progress' };
        const snap = dom.window.eval('(' + apple.inspectPage.toString() + ')(arg)');
        return collectionResult(snap, { capability: 'progress' }, url, apple.provider.home, now);
      } finally {
        dom.window.close();
      }
    };
    // 1. Unmarked single row with an arbitrary non-checkmark SVG must not be accepted.
    expect(evalDOM((doc) => {
      doc.querySelector('[data-testid="popover-menu-item-menu-item-00000000000000000000000000000001"]').remove();
    })).toMatchObject({ status: 'failed', warnings: ['provider_profile_unverified'], records: [] });
    // 2. Two rows marked active must fail closed as ambiguous.
    expect(evalDOM((doc) => {
      const second = doc.querySelector('[data-testid="popover-menu-item-menu-item-00000000000000000000000000000002"]');
      second.setAttribute('aria-checked', 'true');
    })).toMatchObject({ status: 'failed', warnings: ['ambiguous_profile'], records: [] });
    // 3. Active popover row whose avatar src conflicts with header menu-avatar must fail closed.
    expect(evalDOM((doc) => {
      doc.querySelector('[data-testid="menu-avatar"]').setAttribute('src', '/different-avatar.png');
    })).toMatchObject({ status: 'failed', warnings: ['ambiguous_profile'], records: [] });
    // 4. Active popover row whose name conflicts with header menu-avatar alt must fail closed.
    expect(evalDOM((doc) => {
      doc.querySelector('[data-testid="menu-avatar"]').setAttribute('alt', 'Profile B');
    })).toMatchObject({ status: 'failed', warnings: ['ambiguous_profile'], records: [] });
    // 5. Unlabeled/incomplete active row alongside a labeled active row must still be counted as ambiguous.
    expect(evalDOM((doc) => {
      const second = doc.querySelector('[data-testid="popover-menu-item-menu-item-00000000000000000000000000000002"]');
      const btn = second.querySelector('button');
      btn.removeAttribute('aria-label');
      btn.querySelector('.menu-item__label--primary').textContent = '';
      second.setAttribute('aria-checked', 'true');
    })).toMatchObject({ status: 'failed', warnings: ['ambiguous_profile'], records: [] });
  });

  it('supports Prime Video grid-container watchlist layout', () => {
    expect(parse('prime-video', 'watchlist', 'watchlist_grid_container')).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({ external_item_key: 'B00SAMPLE01', title: 'Sample Legal Drama Season 2' })],
    });
  });

  it('extracts Prime Video active-profile span and rejects generic account trigger aria-labels', () => {
    expect(parse('prime-video', 'watchlist', 'watchlist_active_profile_span')).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({ external_item_key: 'B00SAMPLE01', title: 'Sample Legal Drama Season 2' })],
    });
    const url = actualURL('prime-video', 'watchlist');
    const dom = fixtureDOM('prime-video', 'watchlist_active_profile_span', url);
    try {
      const trigger = dom.window.document.querySelector('[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]');
      const activeSpan = trigger.querySelector('[data-testid^="active-profile-"]');
      // Adding a conflicting second active-profile span fails closed as ambiguous.
      const extra = dom.window.document.createElement('span');
      extra.setAttribute('data-testid', 'active-profile-Profile B');
      trigger.appendChild(extra);
      dom.window.arg = { capability: 'watchlist' };
      const inspect = () => dom.window.eval('(' + prime.inspectPage.toString() + ')(arg)');
      expect(collectionResult(inspect(), { capability: 'watchlist' }, url, prime.provider.home, now)).toMatchObject({
        status: 'failed', records: [], warnings: ['ambiguous_profile'],
      });
      // Removing all active-profile spans leaves only the generic aria-label and fails closed.
      activeSpan.remove();
      extra.remove();
      expect(collectionResult(inspect(), { capability: 'watchlist' }, url, prime.provider.home, now)).toMatchObject({
        status: 'failed', records: [], warnings: ['provider_profile_unverified'],
      });
    } finally {
      dom.window.close();
    }
  });

  it('parses Disney+ Continue Watching when heading is on set container and metadata uses divs with hours+minutes', () => {
    expect(parse('disney-plus', 'progress', 'continue_watching_live_layout')).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({
        title: '샘플 히어로 시리즈',
        progress_percent: 51,
        remaining_seconds: 4440,
        external_episode_id: '00000000-0000-4000-8000-000000000101',
      })],
    });
  });

  it('parses HBO Max drop-down-menu profile listbox and Continue Watching aria-label without Watch prefix', () => {
    expect(parse('hbo-max', 'progress', 'continue_watching_dropdown')).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({
        title: 'Sample Comedy Series',
        season_number: 1,
        episode_number: 3,
      })],
    });
  });

  it('parses Netflix button-based profile switcher and /settings/viewed subtitle + span dates', () => {
    expect(parse('netflix', 'progress', 'browse_switch_button', { url: netflix.provider.home })).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({ external_title_id: '90000001' })],
    });
    expect(parse('netflix', 'history', 'viewing_activity_live_layout')).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [
        expect.objectContaining({ watched_date: '2026-12-01', external_episode_id: '90000101' }),
        expect.objectContaining({ watched_date: '2026-11-20', external_title_id: '90000109', title: 'Netflix Title 90000109' }),
      ],
    });
  });
});

async function run(id, input, routes) {
  const script = readFileSync(new URL('../../collectors/' + id + '/collector.js', import.meta.url), 'utf8');
  const { frames, actions, elapsed } = await runFixtureScript(asidePreamble({ timeoutMs: 1000, ...input }) + script, { provider: id, routes });
  expect(frames).toHaveLength(1);
  expect(frames[0]).toMatch(/^MEDIAHUB_RESULT:/);
  expect(actions.filter(([kind]) => kind === 'open')).toEqual([['open', 'about:blank']]);
  expect(actions.at(-1)).toEqual(['close']);
  return { result: JSON.parse(frames[0].slice('MEDIAHUB_RESULT:'.length)), actions, elapsed };
}

describe('bundled Aside collectors', () => {
  it('selects an exact Netflix profile and follows the history redirect', async () => {
    const { home, targets, profileOptions } = netflix.provider;
    const { result, actions } = await run('netflix', { capability: 'history', profileName: 'Profile A', max_items: 1 }, {
      [home]: { fixture: 'profile_gate', actions: [{ selector: profileOptions, index: 0, target: 'active' }] },
      active: { fixture: 'my_netflix', url: home },
      [targets.history]: { fixture: 'viewing_activity', url: actualURL('netflix', 'history') },
    });
    expect(actions).toContainEqual(['click', profileOptions, 0]);
    expect(result).toMatchObject({ status: 'partial', records: [expect.objectContaining({ watched_date: '2025-01-15' })] });
  });

  it('carries verified Netflix home profile across /settings/viewed without a profile menu', async () => {
    const { home, targets } = netflix.provider;
    const { result } = await run('netflix', { capability: 'history', max_items: 1 }, {
      [home]: { fixture: 'browse_switch_button', url: home },
      [targets.history]: { fixture: 'viewing_activity_live_layout', url: actualURL('netflix', 'history') },
    });
    expect(result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'name:Profile A', display_name: 'Profile A' },
      records: [expect.objectContaining({ watched_date: '2026-12-01', external_episode_id: '90000101' })],
    });
  });

  it('returns verified Netflix history when a Show More load stalls', async () => {
    const { home, targets, more } = netflix.provider;
    const viewed = actualURL('netflix', 'history');
    const { result, actions } = await run('netflix', { capability: 'history', timeoutMs: 150 }, {
      [home]: { fixture: 'browse_switch_button' },
      [targets.history]: {
        fixture: 'viewing_activity_live_layout',
        url: viewed,
        actions: [{ selector: more, index: 0, target: 'stalled' }],
      },
      stalled: { fixture: 'viewing_activity_live_layout', url: viewed, hang: true },
    });
    expect(actions).toContainEqual(['click', more, 0]);
    expect(result).toMatchObject({
      status: 'partial',
      warnings: ['incomplete_provider_snapshot'],
      records: [expect.objectContaining({ watched_date: '2026-12-01' }), expect.any(Object)],
    });
  });

  it("checks the profile menu before accepting an already-active display name", async () => {
    const { home, profileMenu } = netflix.provider;
    const { result, actions } = await run("netflix", { capability: "watchlist", profileName: "Profile A" }, {
      [home]: { fixture: "profile_menu_closed", actions: [{ selector: profileMenu, index: 0, target: "duplicate" }] },
      duplicate: { fixture: "profile_menu_duplicate", url: home },
    });
    expect(actions).toContainEqual(["click", profileMenu, 0]);
    expect(result).toMatchObject({ status: "failed", warnings: ["ambiguous_profile"], records: [] });
  });

  it('selects a requested HBO Max profile via the profile menu', async () => {
    const { home, targets, profileOptions } = hbo.provider;
    const { result, actions } = await run('hbo-max', { capability: 'watchlist', profileName: 'Profile A' }, {
      [home]: { fixture: 'profile_menu', actions: [{ selector: profileOptions, index: 1, target: 'selected' }] },
      selected: { fixture: 'continue_watching', url: home },
      [targets.watchlist]: { fixture: 'watchlist' },
    });
    expect(actions).toContainEqual(['click', profileOptions, 1]);
    expect(result).toMatchObject({ status: 'partial', warnings: ['incomplete_watchlist_snapshot', 'unverified_profile_identity'], records: [expect.objectContaining({ title: 'Synthetic Saved Series' })] });
  });

  it('uses Disney+ navigation and leaves a stalled pagination spy partial', async () => {
    const { home, targets, scroll } = disney.provider;
    const { result, actions } = await run('disney-plus', { capability: 'watchlist', timeoutMs: 5000 }, {
      [home]: { fixture: 'continue_watching', url: actualURL('disney-plus', 'progress') },
      [targets.watchlist]: { fixture: 'watchlist', url: actualURL('disney-plus', 'watchlist'),
        actions: [{ selector: scroll, index: 0, target: targets.watchlist }] },
    });
    expect(actions).toContainEqual(['scroll', scroll, 0]);
    expect(result.status).toBe('partial');
  });

  it('closes the tab after a stalled browser operation reaches timeoutMs', async () => {
    const { targets } = prime.provider;
    const { result } = await run('prime-video', { capability: 'watchlist', timeoutMs: 20 }, {
      [targets.watchlist]: { fixture: 'watchlist', hang: true },
    });
    expect(result).toMatchObject({ status: 'failed', records: [], warnings: ['collector_deadline_exceeded'] });
  });

  it('fails closed on Rakuten Viki when signed out on /watchlist or profile is ambiguous/missing', () => {
    expect(parse('rakuten-viki', 'watchlist', 'login', { url: 'https://www.viki.com/watchlist' })).toMatchObject({
      status: 'auth_required', records: [],
      assertion: { authenticated_marker_seen: false, empty_state_sentinel_seen: false, observed_url: 'https://www.viki.com/watchlist' },
    });
    expect(parse('rakuten-viki', 'watchlist', 'ambiguous_profile')).toMatchObject({
      status: 'failed', records: [], warnings: ['ambiguous_profile'],
    });
    const url = actualURL('rakuten-viki', 'watchlist');
    const dom = fixtureDOM('rakuten-viki', 'watchlist', url);
    try {
      const btn = dom.window.document.querySelector('[data-testid="user-menu-button"]');
      btn.setAttribute('aria-label', 'Account');
      btn.querySelector('img').removeAttribute('alt');
      dom.window.arg = { capability: 'watchlist' };
      const page = dom.window.eval('(' + viki.inspectPage.toString() + ')(arg)');
      expect(collectionResult(page, { capability: 'watchlist' }, url, viki.provider.home, now)).toMatchObject({
        status: 'failed', records: [], warnings: ['provider_profile_unverified'],
      });
    } finally {
      dom.window.close();
    }
  });

  it('rejects a Rakuten Viki name and durable ID from separate account triggers', () => {
    const result = parse('rakuten-viki', 'watchlist', 'uncorrelated_profile', {
      input: { profileName: 'Profile A', provider_profile_key: 'name:Profile A' },
    });
    expect(result).toMatchObject({ status: 'failed', records: [], warnings: ['ambiguous_profile'] });
    expect(result).not.toHaveProperty('provider_profile');
  });

  it('uses a Rakuten Viki durable ID only when the active trigger binds it to its name', () => {
    const url = actualURL('rakuten-viki', 'watchlist');
    const dom = fixtureDOM('rakuten-viki', 'watchlist', url);
    try {
      const trigger = dom.window.document.querySelector('[data-testid="user-menu-button"]');
      trigger.querySelector('img').setAttribute('data-user-id', 'synthetic-unverified-id');
      dom.window.arg = { capability: 'watchlist' };
      const inspect = () => dom.window.eval('(' + viki.inspectPage.toString() + ')(arg)');
      expect(inspect()).toMatchObject({ profile: 'Profile A', profileKey: '' });

      trigger.setAttribute('data-profile-id', 'synthetic-bound-id');
      expect(collectionResult(inspect(), dom.window.arg, url, viki.provider.home, now)).toMatchObject({
        status: 'partial',
        provider_profile: { display_name: 'Profile A', external_profile_key: 'id:synthetic-bound-id' },
      });

      trigger.setAttribute('data-user-id', 'synthetic-conflicting-id');
      expect(inspect()).toMatchObject({ profileAmbiguous: true, profile: '', profileKey: '' });
    } finally {
      dom.window.close();
    }
  });

  it('opens the Rakuten Viki dropdown menu to verify live profile, watchlist, empty progress, and signed-out button', async () => {
    const { targets, profileMenu } = viki.provider;
    const { result, actions } = await run('rakuten-viki', { capability: 'watchlist' }, {
      [targets.watchlist]: {
        fixture: 'watchlist_live_collapsed',
        actions: [{ selector: profileMenu, index: 0, target: 'open' }],
      },
      open: { fixture: 'watchlist_live_menu_open', url: targets.watchlist },
    });
    expect(actions).toContainEqual(['click', profileMenu, 0]);
    expect(result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'name:synthetic_user', display_name: 'synthetic_user' },
      records: [expect.objectContaining({ title: 'Synthetic Harbor Romance', external_title_id: '90001c', external_item_key: '90001c' })],
    });

    expect(parse('rakuten-viki', 'progress', 'continue_watching_live_empty')).toMatchObject({
      status: 'complete',
      records: [],
      provider_profile: { external_profile_key: 'name:synthetic_user', display_name: 'synthetic_user' },
      assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: true },
    });

    expect(parse('rakuten-viki', 'watchlist', 'login_live_button')).toMatchObject({
      status: 'auth_required',
      records: [],
      assertion: { authenticated_marker_seen: false, empty_state_sentinel_seen: false },
    });
  });

  it('fails closed on Netflix profile gate without a target profile and recognizes locale-prefixed login URLs', async () => {
    const { home } = netflix.provider;
    const { result, actions } = await run('netflix', { capability: 'watchlist' }, {
      [home]: { fixture: 'profile_gate' },
    });
    expect(actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['provider_profile_unverified'],
    });

    expect(parse('netflix', 'watchlist', 'login', { url: 'https://www.netflix.com/kr/login?nextpage=synthetic' })).toMatchObject({
      status: 'auth_required',
      records: [],
      assertion: { authenticated_marker_seen: false, observed_url: 'https://www.netflix.com/kr/login' },
    });

    // Directly exercise the locale-prefixed login URL check without a password input in the DOM.
    const url = 'https://www.netflix.com/kr-en/login?nextpage=synthetic';
    const dom = new JSDOM('<!doctype html><html lang="en"><body><main><h1>Sign In</h1></main></body></html>', { url, runScripts: 'dangerously' });
    try {
      dom.window.arg = { capability: 'watchlist', profileOptions: netflix.provider.profileOptions };
      const snap = dom.window.eval('(' + netflix.inspectPage.toString() + ')(arg)');
      expect(collectionResult(snap, { capability: 'watchlist' }, url, netflix.provider.home, now)).toMatchObject({
        status: 'auth_required',
        records: [],
        assertion: { authenticated_marker_seen: false, observed_url: 'https://www.netflix.com/kr-en/login' },
      });
    } finally {
      dom.window.close();
    }
  });

  it('selects a single unlocked Netflix profile with Unicode NFC normalization and case-insensitive matching', async () => {
    const { home, targets, profileOptions } = netflix.provider;
    const nfdKorean = '테스트'.normalize('NFD');
    expect(nfdKorean).not.toBe('테스트'.normalize('NFC'));

    const { result, actions } = await run('netflix', {
      capability: 'watchlist',
      target_profile_name: `  ${nfdKorean}  `,
    }, {
      [home]: { fixture: 'profile_gate_multi', actions: [{ selector: profileOptions, index: 0, target: 'active' }] },
      active: { fixture: 'my_netflix_ko', url: home },
      [targets.watchlist]: { fixture: 'my_netflix_ko', url: targets.watchlist },
    });
    expect(actions.filter(([kind]) => kind === 'click')).toEqual([['click', profileOptions, 0]]);
    expect(result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'id:PROFILE_KO_GUID', display_name: '테스트' },
      records: [expect.objectContaining({ external_item_key: '90000012', title: 'Synthetic Movie Two' })],
    });

    // A known gate GUID verifies the active page even if its header omits it.
    const asciiRun = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'profile a',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: { fixture: 'profile_gate', actions: [{ selector: profileOptions, index: 0, target: 'active' }] },
      active: { fixture: 'browse_switch_button', url: home },
    });
    expect(asciiRun.actions.filter(([kind]) => kind === 'click')).toEqual([['click', profileOptions, 0]]);
    expect(asciiRun.result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
    });
  });

  it('clicks the verified Netflix tile after hydration reorders the roster', async () => {
    const { home, profileOptions } = netflix.provider;
    const { result, actions } = await run('netflix', { capability: 'progress', target_profile_name: 'Profile A' }, {
      [home]: {
        fixture: 'profile_gate',
        afterFirstInspect(document) {
          const [first, second] = document.querySelectorAll(profileOptions);
          second.after(first);
        },
        actions: [{ selector: profileOptions, index: 1, target: 'active' }],
      },
      active: { fixture: 'my_netflix', url: home },
    });
    expect(actions.filter(([kind]) => kind === 'click')).toEqual([['click', profileOptions, 1]]);
    expect(result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID' },
    });
  });

  it.each([false, true])('treats Netflix sigma case variants as ambiguous (hydration changes the roster: %s)', async (hydrate) => {
    const { home, profileOptions } = netflix.provider;
    const renameTile = (document, index, name) => {
      const tile = document.querySelectorAll(profileOptions)[index];
      tile.querySelector('img').alt = name;
      tile.querySelector('span').textContent = name;
    };
    const { result, actions } = await run('netflix', { capability: 'progress', target_profile_name: 'Σ' }, {
      [home]: {
        fixture: 'profile_gate',
        prepare(document) {
          renameTile(document, 0, 'Σ');
          if (!hydrate) renameTile(document, 1, 'ς');
        },
        afterFirstInspect(document) {
          if (hydrate) renameTile(document, 1, 'ς');
        },
      },
    });
    expect(actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(result).toMatchObject({ status: 'failed', warnings: ['ambiguous_profile'], records: [] });
  });

  it('retains the stored decomposed name-only key when Netflix has no durable ID', async () => {
    const { home, targets, profileMenu } = netflix.provider;
    const displayName = '테스트';
    const legacyKey = 'name:' + displayName.normalize('NFD');
    const { result, actions } = await run('netflix', {
      capability: 'history',
      provider_profile_key: legacyKey,
      profileName: displayName,
      target_profile_name: displayName,
      max_items: 1,
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare(document) {
          document.querySelector(profileMenu + ' img').alt = displayName;
        },
      },
      [targets.history]: {
        fixture: 'viewing_activity_live_layout',
        url: actualURL('netflix', 'history'),
        prepare(document) {
          document.querySelector('[data-uia$="TitleBlock+Subtitle"]').textContent = displayName + ' 님';
        },
      },
    });
    expect(actions).toContainEqual(['goto', targets.history]);
    expect(result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: legacyKey, display_name: displayName },
      records: [expect.objectContaining({ external_episode_id: '90000101' })],
    });
  });

  it.each([
    ['target_profile_locked', (tile) => tile.setAttribute('data-pin-locked', 'true')],
    ['target_profile_not_found', (tile) => tile.remove()],
    ['ambiguous_profile', (tile) => tile.after(tile.cloneNode(true))],
    ['profile_identity_mismatch', (tile) => tile.setAttribute('data-profile-guid', 'REPLACEMENT_GUID')],
  ])('refuses a Netflix click if the verified roster changes to %s', async (warning, mutate) => {
    const { home, profileOptions } = netflix.provider;
    const { result, actions } = await run('netflix', { capability: 'progress', target_profile_name: 'Profile A' }, {
      [home]: {
        fixture: 'profile_gate',
        afterFirstInspect(document) {
          mutate(document.querySelector(profileOptions));
        },
      },
    });
    expect(actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(result).toMatchObject({ status: 'failed', warnings: [warning], records: [] });
  });

  it('fails closed with zero clicks on Netflix gate when target_profile_name is missing, duplicated, or PIN-locked', async () => {
    const { home } = netflix.provider;

    // Zero matches -> target_profile_not_found, 0 clicks.
    const missing = await run('netflix', { capability: 'watchlist', target_profile_name: 'Nonexistent Profile' }, {
      [home]: { fixture: 'profile_gate_multi' },
    });
    expect(missing.actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(missing.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['target_profile_not_found'],
    });

    // Multiple matches -> ambiguous_profile, 0 clicks.
    const duplicate = await run('netflix', { capability: 'watchlist', target_profile_name: 'duplicate' }, {
      [home]: { fixture: 'profile_gate_multi' },
    });
    expect(duplicate.actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(duplicate.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['ambiguous_profile'],
    });

    // PIN-locked matching profile -> target_profile_locked, 0 clicks.
    const locked = await run('netflix', { capability: 'watchlist', target_profile_name: 'Locked Profile' }, {
      [home]: { fixture: 'profile_gate_multi' },
    });
    expect(locked.actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(locked.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['target_profile_locked'],
    });
  });

  it('handles active Netflix profile mismatch by switching only to a single unlocked target or failing closed', async () => {
    const { home, targets, profileOptions } = netflix.provider;

    // 1. Mismatched active profile ("Profile B"), target ("Profile A") is unlocked in menu -> switch and collect.
    const switched = await run('netflix', { capability: 'watchlist', target_profile_name: 'Profile A' }, {
      [home]: { fixture: 'my_netflix_other', actions: [{ selector: profileOptions, index: 1, target: 'switched' }] },
      switched: { fixture: 'my_netflix', url: home },
      [targets.watchlist]: { fixture: 'my_netflix', url: targets.watchlist },
    });
    expect(switched.actions.filter(([kind]) => kind === 'click')).toEqual([['click', profileOptions, 1]]);
    expect(switched.result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
      records: [expect.objectContaining({ external_item_key: '90000003' }), expect.objectContaining({ external_item_key: '90000004' })],
    });

    // 2. Mismatched active profile ("Profile B"), target ("Locked Profile") is PIN-locked -> fail closed, 0 clicks, 0 records.
    const lockedMismatch = await run('netflix', { capability: 'watchlist', target_profile_name: 'Locked Profile' }, {
      [home]: { fixture: 'my_netflix_other' },
    });
    expect(lockedMismatch.actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(lockedMismatch.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['target_profile_locked'],
    });

    // 3. Mismatched active profile ("Profile B"), target ("Other Missing") not in menu -> fail closed, 0 clicks, 0 records.
    const missingMismatch = await run('netflix', { capability: 'watchlist', target_profile_name: 'Other Missing' }, {
      [home]: { fixture: 'my_netflix_other' },
    });
    expect(missingMismatch.actions.filter(([kind]) => kind === 'click')).toEqual([]);
    expect(missingMismatch.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['profile_identity_mismatch'],
    });
  });

  it('extracts durable Netflix active profile GUID when already inside profile across history, progress, and watchlist (including post-upgrade)', async () => {
    const { home, targets } = netflix.provider;
    const viewed = actualURL('netflix', 'history');
    const addTransferAndReact = (document, win, { guid = 'PROFILE_A_GUID', name = 'Profile A', transferHref = `/account/profile/transfer/${guid}` } = {}) => {
      const menu = document.querySelector('[data-uia="navigation+profile-menu"]');
      if (menu && transferHref) {
        const a = document.createElement('a');
        a.setAttribute('data-uia', 'navigation+profile-menu+transfer-profile');
        a.setAttribute('href', transferHref);
        a.textContent = 'Transfer Profile';
        menu.appendChild(a);
      }
      if (guid && name) {
        win.netflix = { reactContext: { models: { userInfo: { data: { guid, name } } } } };
      }
    };

    // Pass 1: legacy name: key upgrades to id:PROFILE_A_GUID when already inside profile (no gate shown).
    const pass1History = await run('netflix', {
      capability: 'history',
      target_profile_name: 'Profile A',
      provider_profile_key: 'name:Profile A',
      profileName: 'Profile A',
      max_items: 1,
    }, {
      [home]: { fixture: 'browse_switch_button', prepare: (doc, win) => addTransferAndReact(doc, win) },
      [targets.history]: {
        fixture: 'viewing_activity_live_layout',
        url: viewed,
        prepare: (_doc, win) => {
          win.netflix = { reactContext: { models: { userInfo: { data: { guid: 'PROFILE_A_GUID', name: 'Profile A' } } } } };
        },
      },
    });
    expect(pass1History.result).toMatchObject({
      status: 'partial',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
      records: [expect.objectContaining({ external_episode_id: '90000101' })],
    });

    // Pass 2: targeting the upgraded durable id:PROFILE_A_GUID succeeds across all 3 capabilities without profile_identity_mismatch.
    for (const [capability, routeMap] of [
      ['history', {
        [home]: { fixture: 'browse_switch_button', prepare: (doc, win) => addTransferAndReact(doc, win) },
        [targets.history]: {
          fixture: 'viewing_activity_live_layout',
          url: viewed,
          prepare: (_doc, win) => {
            win.netflix = { reactContext: { models: { userInfo: { data: { guid: 'PROFILE_A_GUID', name: 'Profile A' } } } } };
          },
        },
      }],
      ['progress', {
        [home]: { fixture: 'browse_switch_button', prepare: (doc, win) => addTransferAndReact(doc, win) },
      }],
      ['watchlist', {
        [home]: { fixture: 'browse_switch_button', prepare: (doc, win) => addTransferAndReact(doc, win) },
        [targets.watchlist]: {
          fixture: 'browse_switch_button',
          url: targets.watchlist,
          prepare: (doc, win) => {
            addTransferAndReact(doc, win);
            const sec = doc.querySelector('[data-uia^="carousel-row-section-"]');
            sec.querySelector('h2').textContent = 'My List';
            const card = sec.querySelector('[data-uia="progress-card"]');
            card.setAttribute('data-uia', 'standard-card');
          },
        },
      }],
    ]) {
      const res = await run('netflix', {
        capability,
        target_profile_name: 'Profile A',
        provider_profile_key: 'id:PROFILE_A_GUID',
        profileName: 'Profile A',
        max_items: 1,
      }, routeMap);
      expect(res.result).toMatchObject({
        provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
      });
      expect(res.result.status).not.toBe('failed');
      expect(res.result.records.length).toBeGreaterThan(0);
    }

    // Works via reactContext alone (e.g. if transfer-profile link is absent) and ignores stale reactContext from a different name.
    const reactOnly = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc, win) => addTransferAndReact(doc, win, { transferHref: '' }),
      },
    });
    expect(reactOnly.result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
    });

    const staleReact = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc, win) => {
          addTransferAndReact(doc, win, { guid: 'PROFILE_A_GUID', name: 'Profile A' });
          win.netflix.reactContext.models.userInfo.data = { guid: 'PROFILE_B_GUID', name: 'Profile B' };
        },
      },
    });
    expect(staleReact.result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:PROFILE_A_GUID', display_name: 'Profile A' },
    });
  });

  it('fails closed on Netflix when active GUID is mismatched, conflicting, foreign-origin, or belongs to another menu profile', async () => {
    const { home } = netflix.provider;

    // 1. Mismatched active GUID (expected PROFILE_A_GUID, observed OTHER_GUID) -> profile_identity_mismatch.
    const mismatched = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc, win) => {
          win.netflix = { reactContext: { models: { userInfo: { data: { guid: 'OTHER_GUID', name: 'Profile A' } } } } };
        },
      },
    });
    expect(mismatched.result).toMatchObject({ status: 'failed', records: [], warnings: ['profile_identity_mismatch'] });

    // 2. Conflicting transfer-profile GUID vs reactContext GUID for the same name -> ambiguous_profile.
    const conflicting = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc, win) => {
          const menu = doc.querySelector('[data-uia="navigation+profile-menu"]');
          const a = doc.createElement('a');
          a.setAttribute('data-uia', 'navigation+profile-menu+transfer-profile');
          a.setAttribute('href', '/account/profile/transfer/PROFILE_A_GUID');
          menu.appendChild(a);
          win.netflix = { reactContext: { models: { userInfo: { data: { guid: 'CONFLICTING_GUID', name: 'Profile A' } } } } };
        },
      },
    });
    expect(conflicting.result).toMatchObject({ status: 'failed', records: [], warnings: ['ambiguous_profile'] });

    // 3. reactContext GUID collides with an unselected switcher option -> ambiguous_profile.
    const collidesOther = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_B_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (_doc, win) => {
          win.netflix = { reactContext: { models: { userInfo: { data: { guid: 'PROFILE_B_GUID', name: 'Profile A' } } } } };
        },
      },
    });
    expect(collidesOther.result).toMatchObject({ status: 'failed', records: [], warnings: ['ambiguous_profile'] });

    // 4. Foreign-origin transfer-profile link is ignored -> fails closed with profile_identity_mismatch when durable ID is expected.
    const foreignTransfer = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc) => {
          const menu = doc.querySelector('[data-uia="navigation+profile-menu"]');
          const a = doc.createElement('a');
          a.setAttribute('data-uia', 'navigation+profile-menu+transfer-profile');
          a.setAttribute('href', 'https://evil.example/account/profile/transfer/PROFILE_A_GUID');
          menu.appendChild(a);
        },
      },
    });
    expect(foreignTransfer.result).toMatchObject({ status: 'failed', records: [], warnings: ['profile_identity_mismatch'] });

    // 5. Two same-origin transfer-profile links with different GUIDs -> fails closed as ambiguous_profile with 0 records.
    const duplicateTransferLinks = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc) => {
          const menu = doc.querySelector('[data-uia="navigation+profile-menu"]');
          for (const guid of ['PROFILE_A_GUID', 'CONFLICTING_GUID']) {
            const a = doc.createElement('a');
            a.setAttribute('data-uia', 'navigation+profile-menu+transfer-profile');
            a.setAttribute('href', `/account/profile/transfer/${guid}`);
            menu.appendChild(a);
          }
        },
      },
    });
    expect(duplicateTransferLinks.result).toMatchObject({ status: 'failed', records: [], warnings: ['ambiguous_profile'] });

    // 6. Trigger and avatar exposing conflicting data-profile-guid values -> fails closed as ambiguous_profile with 0 records.
    const conflictingTriggerAvatar = await run('netflix', {
      capability: 'progress',
      target_profile_name: 'Profile A',
      provider_profile_key: 'id:PROFILE_A_GUID',
    }, {
      [home]: {
        fixture: 'browse_switch_button',
        prepare: (doc) => {
          const trigger = doc.querySelector(netflix.provider.profileMenu);
          trigger.setAttribute('data-profile-guid', 'PROFILE_A_GUID');
          trigger.querySelector('img').setAttribute('data-profile-guid', 'CONFLICTING_GUID');
        },
      },
    });
    expect(conflictingTriggerAvatar.result).toMatchObject({ status: 'failed', records: [], warnings: ['ambiguous_profile'] });
  });

  it('recovers from transient Disney+ navigation and context-destroyed errors while failing closed on persistent or auth errors', async () => {
    const { home, targets } = disney.provider;

    // 1. Transient net::ERR_ABORTED on goto followed by recovery -> succeeds cleanly.
    const gotoRecovered = await run('disney-plus', { capability: 'progress', timeoutMs: 5000 }, {
      [home]: {
        fixture: 'continue_watching',
        url: actualURL('disney-plus', 'progress'),
        gotoErrors: ['page.goto: net::ERR_ABORTED at https://www.disneyplus.com/home'],
      },
    });
    expect(gotoRecovered.actions.filter(([kind]) => kind === 'goto')).toHaveLength(2);
    expect(gotoRecovered.result).toMatchObject({
      status: 'complete',
      records: [expect.objectContaining({ external_episode_id: '00000000-0000-4000-8000-000000000101' })],
    });

    // 2. Transient Execution context was destroyed during redirect/hydration followed by recovery -> succeeds cleanly.
    const evalRecovered = await run('disney-plus', { capability: 'watchlist', timeoutMs: 5000 }, {
      [home]: {
        fixture: 'continue_watching',
        url: actualURL('disney-plus', 'progress'),
        evaluateErrors: ['Execution context was destroyed, most likely because of a navigation'],
      },
      [targets.watchlist]: {
        fixture: 'watchlist',
        url: actualURL('disney-plus', 'watchlist'),
        evaluateErrors: ['Cannot find context with specified id'],
        actions: [{ selector: disney.provider.scroll, index: 0, target: targets.watchlist }],
      },
    });
    expect(evalRecovered.result).toMatchObject({
      status: 'partial',
      records: [
        expect.objectContaining({ title: '샘플 판타지 시리즈' }),
        expect.any(Object),
        expect.any(Object),
      ],
    });

    // 3. Persistent transient errors exceeding retry budget -> fails closed as browser_operation_failed.
    const persistent = await run('disney-plus', { capability: 'progress', timeoutMs: 5000 }, {
      [home]: {
        fixture: 'continue_watching',
        url: actualURL('disney-plus', 'progress'),
        gotoErrors: ['net::ERR_ABORTED', 'net::ERR_ABORTED', 'net::ERR_ABORTED'],
      },
    });
    expect(persistent.actions.filter(([kind]) => kind === 'goto')).toHaveLength(3);
    expect(persistent.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['browser_operation_failed'],
    });

    // 4. Non-transient error -> fails immediately without retrying.
    const nonTransient = await run('disney-plus', { capability: 'progress', timeoutMs: 5000 }, {
      [home]: {
        fixture: 'continue_watching',
        url: actualURL('disney-plus', 'progress'),
        evaluateErrors: ['TypeError: unexpected script error'],
      },
    });
    expect(nonTransient.actions.filter(([kind]) => kind === 'goto')).toHaveLength(1);
    expect(nonTransient.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['browser_operation_failed'],
    });

    // 5. Auth failure after transient goto recovery -> still reports auth_required (never masked).
    const authAfterRetry = await run('disney-plus', { capability: 'progress', timeoutMs: 5000 }, {
      [home]: {
        fixture: 'login',
        url: 'https://www.disneyplus.com/login',
        gotoErrors: ['net::ERR_ABORTED'],
      },
    });
    expect(authAfterRetry.result).toMatchObject({
      status: 'auth_required',
      records: [],
      assertion: { authenticated_marker_seen: false },
    });
  });

  it('supports Apple TV canonical channel home redirects across locales and fails closed on unrelated channels', () => {
    for (const channelURL of [
      'https://tv.apple.com/us/channel/apple-tv/tvs.sbd.4000',
      'https://tv.apple.com/kr/channel/apple-tv/tvs.sbd.4000',
    ]) {
      expect(parse('apple-tv', 'progress', 'continue_watching_popover_profile', { url: channelURL })).toMatchObject({
        status: 'complete',
        provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
        records: [expect.objectContaining({ remaining_seconds: 1680, season_number: 1, episode_number: 2 })],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: false, observed_url: channelURL },
      });
      expect(parse('apple-tv', 'watchlist', 'continue_watching_popover_profile', { url: channelURL })).toMatchObject({
        status: 'partial',
        warnings: ['incomplete_watchlist_snapshot'],
        provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
        records: [expect.objectContaining({ title: 'Sample Thriller' })],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: false, observed_url: channelURL },
      });
    }

    for (const unrelatedURL of [
      'https://tv.apple.com/us/channel/mls/tvs.sbd.7000',
      'https://tv.apple.com/us/channel/other/tvs.sbd.241000',
    ]) {
      expect(parse('apple-tv', 'progress', 'continue_watching_popover_profile', { url: unrelatedURL })).toMatchObject({
        status: 'failed',
        records: [],
        warnings: ['provider_selectors_changed'],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: false, observed_url: unrelatedURL },
      });
      expect(parse('apple-tv', 'watchlist', 'continue_watching_popover_profile', { url: unrelatedURL })).toMatchObject({
        status: 'failed',
        records: [],
        warnings: ['provider_selectors_changed'],
        assertion: { authenticated_marker_seen: true, empty_state_sentinel_seen: false, observed_url: unrelatedURL },
      });
    }
  });

  it('opens Apple TV popover via menuTrigger after cold-load hydration while exiting promptly on signed-out pages', async () => {
    const { home, profileMenu } = apple.provider;
    const channelURL = 'https://tv.apple.com/us/channel/apple-tv/tvs.sbd.4000';

    // 1. Collapsed popover with menuTrigger and no avatar alt opens immediately (0ms wait).
    const immediate = await run('apple-tv', { capability: 'progress', timeoutMs: 20000 }, {
      [home]: {
        fixture: 'continue_watching_popover_profile',
        url: channelURL,
        prepare(doc) {
          doc.querySelector('[data-testid="popover-menu"]').remove();
        },
        actions: [{ selector: profileMenu, index: 0, target: 'open' }],
      },
      open: { fixture: 'continue_watching_popover_profile', url: channelURL },
    });
    expect(immediate.elapsed).toBe(0);
    expect(immediate.actions).toContainEqual(['click', profileMenu, 0]);
    expect(immediate.result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
      records: [expect.objectContaining({ remaining_seconds: 1680, season_number: 1, episode_number: 2 })],
      assertion: { authenticated_marker_seen: true, observed_url: channelURL },
    });

    // 2. Cold-load SPA redirect + auth hydration taking 7s (> old 5s limit) succeeds within bounded patience.
    const coldLoad = await run('apple-tv', { capability: 'progress', timeoutMs: 30000 }, {
      [home]: {
        fixture: 'continue_watching_popover_profile',
        url: home,
        prepare(doc) {
          doc.querySelector('[data-testid="popover-menu-trigger"]').remove();
          doc.querySelector('[data-testid="popover-menu"]').remove();
        },
        beforeInspect(doc, now, setURL) {
          if (now >= 7000 && !doc.querySelector(profileMenu)) {
            setURL(channelURL);
            const auth = doc.querySelector('[data-testid="auth-content"]');
            const btn = doc.createElement('button');
            btn.setAttribute('data-testid', 'popover-menu-trigger');
            btn.innerHTML = '<img data-testid="menu-avatar" src="/placeholder-avatar.png" />';
            auth.appendChild(btn);
          }
        },
        actions: [{ selector: profileMenu, index: 0, target: 'open' }],
      },
      open: { fixture: 'continue_watching_popover_profile', url: channelURL },
    });
    expect(coldLoad.elapsed).toBe(7000);
    expect(coldLoad.actions).toContainEqual(['click', profileMenu, 0]);
    expect(coldLoad.result).toMatchObject({
      status: 'complete',
      provider_profile: { external_profile_key: 'id:00000000000000000000000000000001', display_name: 'Profile A' },
      assertion: { authenticated_marker_seen: true, observed_url: channelURL },
    });

    // 3. Unhydrated page with no auth/menuTrigger stops at bounded patience (15s) instead of burning full 30s timeout.
    const unhydrated = await run('apple-tv', { capability: 'progress', timeoutMs: 30000 }, {
      [home]: {
        fixture: 'continue_watching_popover_profile',
        url: home,
        prepare(doc) {
          doc.querySelector('[data-testid="popover-menu-trigger"]').remove();
          doc.querySelector('[data-testid="popover-menu"]').remove();
        },
      },
    });
    expect(unhydrated.elapsed).toBe(15000);
    expect(unhydrated.result).toMatchObject({
      status: 'failed',
      records: [],
      warnings: ['authenticated_marker_missing'],
    });

    // 4. Signed-out page exits promptly (0ms wait) without waiting for cold-load patience.
    const signedOut = await run('apple-tv', { capability: 'progress', timeoutMs: 30000 }, {
      [home]: { fixture: 'login', url: 'https://tv.apple.com/us/login' },
    });
    expect(signedOut.elapsed).toBe(0);
    expect(signedOut.result).toMatchObject({
      status: 'auth_required',
      records: [],
      assertion: { authenticated_marker_seen: false, observed_url: 'https://tv.apple.com/us/login' },
    });
  });
});
