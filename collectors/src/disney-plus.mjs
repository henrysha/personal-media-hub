export const provider = {
  home: 'https://www.disneyplus.com/home',
  targets: { progress: 'https://www.disneyplus.com/home', watchlist: 'https://www.disneyplus.com/browse/watchlist' },
  scroll: '[data-testid="grid-pagination-spy"]',
};

export function inspectPage({ capability }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const text = (el) => el?.textContent.trim() || '';
  const nav = q('[data-testid="explore-ui-nav-primary"]');
  const profile = nav && q('[data-testid="account-dropdown"] [data-testid="dropdown-active-profile"]', nav);
  const signedOut = /\/(?:login|select-profile)(?:\/|$)/.test(location.pathname) || !!q('input[type="email"]');
  const page = { signedOut, authenticated: !!profile, profile: text(profile), profileKey: profile?.getAttribute('data-profile-id') };
  if (signedOut) return page;
  const id = (el, path) => {
    const url = URL.canParse(el?.href) && new URL(el.href);
    return url && url.origin === location.origin &&
      url.pathname.match(new RegExp('/' + path + '([a-f0-9-]{36})/?$', 'i'))?.[1];
  };

  if (capability === 'watchlist') {
    if (!/\/browse\/watchlist\/?$/.test(location.pathname)) {
      page.watchlistURL = nav && (q('a[href="/browse/watchlist"]', nav) || q('a[href$="/browse/watchlist"]', nav))?.href;
      return page;
    }
    const grid = q('main [data-testid="set-grid"]');
    const section = grid?.closest('[data-testid="set-section"]');
    page.rows = (grid ? all('[data-testid="set-item"]', grid) : []).map((el) => {
      const key = id(el, 'browse/entity-');
      const name = el.getAttribute('aria-label')?.trim()
        .replace(/(?:\s+Disney\+ Original)?\s*(?:이 콘텐츠에 대한 정보를 보려면 선택하세요\.?|Select to view (?:more )?(?:information|details)(?: about this title)?\.?)$/i, '').trim();
      return key && name ? { title: name, external_title_id: key, external_item_key: key } : null;
    });
    page.more = !!(section && q('[data-testid="grid-pagination-spy"]', section));
    return page;
  }

  if (!/\/home\/?$/.test(location.pathname)) return page;
  const isCWHeading = (heading) => /^(?:Continue Watching|시청 중인 콘텐츠)$/i.test(text(heading));
  const section = all('[data-testid="set"], [data-testid="set-section"]').find((el) =>
    all('h1,h2,h3,h4', el).some(isCWHeading));
  const directText = (el) => [...el.childNodes].filter((n) => n.nodeType === 3).map((n) => n.textContent.trim()).filter(Boolean).join(' ');
  const parseRemaining = (raw) => {
    if (!raw || !/(?:남음|left)/i.test(raw)) return undefined;
    const hm = raw.match(/^(?:(\d+)\s*(?:시간|hr?s?)\s*)?(\d+)\s*(?:분|m(?:in(?:utes?)?)?)\s*(?:남음|left)$/i);
    if (hm) return (Number(hm[1] || 0) * 60 + Number(hm[2])) * 60;
    const hOnly = raw.match(/^(\d+)\s*(?:시간|hr?s?)\s*(?:남음|left)$/i);
    if (hOnly) return Number(hOnly[1]) * 3600;
    return undefined;
  };
  page.rows = (section ? all('[data-testid="set-item"]', section) : []).map((el) => {
    const metadata = el.nextElementSibling?.matches('[data-testid="cw-set-item-metadata"]') && el.nextElementSibling;
    const leafDivs = metadata ? all('div', metadata).map(directText).filter(Boolean) : [];
    const spans = metadata ? all('span', metadata).map(text).filter(Boolean) : [];
    let remaining, title, episode;
    if (leafDivs.length >= 2) {
      [remaining, title] = leafDivs;
      episode = spans[0] || '';
    } else {
      [remaining, title, episode] = metadata ? all('span', metadata).map(text) : [];
    }
    const key = id(metadata, 'browse/entity-');
    const playbackID = id(el, 'play/');
    const progress = q('progress[value]', el);
    if (!key || !playbackID || !title || !progress) return null;
    const remainingSeconds = parseRemaining(remaining);
    const hasEpisode = /(?:시즌\s*\d+|season\s*\d+|\bS\d+\b)/i.test(episode || '');
    const fraction = progress.value / progress.max;
    // Rounded minutes remaining and a bar do not reveal exact seconds played.
    return {
      title, external_title_id: key,
      ...(hasEpisode ? { external_episode_id: playbackID } : {}),
      ...(remainingSeconds !== undefined ? { remaining_seconds: remainingSeconds } : {}),
      progress_percent: fraction * 100,
    };
  });
  return page;
}
