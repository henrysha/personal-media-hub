export const provider = {
  home: 'https://www.hbomax.com/',
  targets: {
    progress: 'https://www.hbomax.com/my-stuff?tab=continue-watching',
    watchlist: 'https://www.hbomax.com/my-stuff',
  },
  profileMenu: '[data-testid="profile_button"]',
  profileOptions: '[role="menu"] [role="menuitemradio"], [data-testid="profile-select"] [role="button"], [data-testid="drop-down-menu"] button, [data-testid="drop-down-menu"] [data-testid="profile_icon"]',
};

export function inspectPage({ capability, profileOptions }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const clean = (value) => (value || '').replace(/[\u2066-\u2069]/g, '').trim();
  const nav = q('[data-testid="navigationMenu"]');
  const button = nav && q('[data-testid="profile_button"]', nav);
  const options = all(profileOptions).map((el, index) => ({
    index, name: clean(q('img[alt]', el)?.getAttribute('alt') || el.getAttribute('aria-label') || el.textContent),
    key: el.getAttribute('data-profile-id') || '',
    selected: el.getAttribute('aria-checked') === 'true' || el.getAttribute('aria-current') === 'true' ||
      (el.tagName === 'BUTTON' && !!el.closest('[data-testid="drop-down-menu"]')),
  }));
  const selected = options.filter((option) => option.selected);
  const activeKey = button?.getAttribute('data-profile-id');
  const profile = selected[0]?.name ||
    clean(button && (q('img[alt]', button)?.getAttribute('alt') || button.textContent));
  const page = {
    signedOut: /\/(?:login|sign-in)(?:\/|$)/.test(location.pathname) || !!q('input[type="password"]'),
    authenticated: !!(button && q('[data-testid="my-stuff_button"]', nav)),
    profile: /^(?:Profile Menu|Profile)$/i.test(profile) ? '' : profile,
    gate: /\/profile-select\/?$/.test(location.pathname),
    options,
    profileRoster: options.length > 0,
    profileKey: activeKey || selected[0]?.key || '',
    profileAmbiguous: selected.length > 1 || !!(activeKey && selected[0]?.key && selected[0].key !== activeKey),
  };
  if (page.signedOut || !/^\/my-stuff\/?$/.test(location.pathname)) return page;

  const watchlist = capability === 'watchlist';
  const tab = watchlist ? 'my-list_Tab' : 'continue-watching_Tab';
  if (!q('[data-testid="' + tab + '"][aria-selected="true"]')) return page;
  const grid = q(watchlist ? '[data-testid="my-stuff-page-rail-my-list_grid"]' :
    '[data-testid="my-stuff-page-rail-continue-watching_grid"]');
  const visibleMarker = (selector) => {
    const marker = q(selector);
    return !!(marker?.textContent.trim() && !marker.closest('[hidden], [aria-hidden="true"]') &&
      getComputedStyle(marker).display !== 'none' && getComputedStyle(marker).visibility !== 'hidden');
  };
  page.empty = watchlist && visibleMarker('[data-testid="empty_my_list_tab_title"]') &&
    visibleMarker('[data-testid="empty_my_list_tab_text"]');
  // The populated grid has no verified end marker or total count.
  page.partial = watchlist && !page.empty;
  const cards = grid ? all('a[data-testid$="_tile"]', grid) : [];
  page.rows = cards.filter((el) => !el.closest('[data-testid="my-stuff-page-rail-for-you_rail"]')).map((el) => {
    if (!URL.canParse(el.href)) return null;
    const url = new URL(el.href);
    const label = clean(el.getAttribute('aria-label'));
    if (url.origin !== location.origin) return null;
    if (watchlist) {
      const key = url.pathname.match(/^\/(?:show|movie)\/(?:[^/]+\/)?([a-f0-9-]{36})\/?$/i)?.[1];
      const title = label.replace(/\.\s+\d+ of \d+\.?(?:\s+.*)?$/i, '') || clean(el.textContent);
      return key && title ? { title, external_title_id: key, external_item_key: key } : null;
    }
    const key = url.pathname.match(/^\/video\/watch\/([a-f0-9-]{36})\/?$/i)?.[1];
    const cleaned = label.replace(/^(?:Watch|Resume|Continue)\s+/i, '');
    const episode = cleaned.match(/^(.+?)\.\s*Season (\d+), Episode (\d+):\s*(.+?)(?:\.\s*(?:Row\b|Column\b|[A-Za-z]+\s+\d+\s+of\s+\d+)|$)/i);
    if (!key || !cleaned) return null;
    if (episode) {
      return {
        title: episode[1], external_episode_id: key,
        season_number: Number(episode[2]), episode_number: Number(episode[3]),
      };
    }
    return { title: cleaned.split(/\.\s+(?:Row\b|Column\b|[A-Za-z]+\s+\d+\s+of\s+\d+)/i)[0], external_title_id: key };
  });
  return page;
}
