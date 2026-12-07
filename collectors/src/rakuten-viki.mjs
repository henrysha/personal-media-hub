export const provider = {
  home: 'https://www.viki.com/',
  targets: {
    progress: 'https://www.viki.com/continue-watching',
    watchlist: 'https://www.viki.com/watchlist',
  },
  profileMenu: '[aria-label="Expand Profile"]',
  openMenuForAuth: true,
};

export function inspectPage({ capability }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const text = (el) => el?.textContent.trim() || '';
  const cleanTitle = (raw) => (raw || '').replace(/^View\s+/i, '').trim();

  const header = q('header, nav') || document;
  const menu = q('[role="menu"][data-slot="dropdown-menu-content"], [data-slot="dropdown-menu-content"]');
  const isLoginControl = (el) =>
    /^(?:log\s*in|sign\s*in|log\s*in\s+to\s+continue)$/i.test(el.getAttribute('aria-label')?.trim() || text(el));
  const hasLoginButton =
    all('button, a', header).some(isLoginControl) ||
    (menu ? all('button, a, [role="menuitem"]', menu).some(isLoginControl) : false) ||
    !!q('[data-what="login_button"]');
  const signedOut =
    /\/(?:users\/)?(?:sign[_-]?in|login)(?:\/|$)/i.test(location.pathname) ||
    hasLoginButton ||
    !!q('input[type="password"]');
  const blocked = !!q('[data-testid="page-error"], #cf-challenge-running, form[action*="captcha"]');

  const triggerSelector = '[data-testid="user-menu-button"], [data-testid="account-menu-trigger"], [data-testid="user-avatar"]';
  const triggers = all(triggerSelector, header);
  const menuTrigger = !!q('[aria-label="Expand Profile"]', header);
  const unique = (values) => [...new Set(values.filter(Boolean))];
  const cleanProfileName = (raw) => {
    const name = (raw || '').trim()
      .replace(/^(?:Open\s+)?(?:Account|Profile|User)\s+menu\s+(?:for\s+)?/i, '').trim();
    return /^(?:Open\s+)?(?:Account|Profile|User)(?:\s+(?:menu|avatar))?$/i.test(name) ? '' : name;
  };
  const profiles = triggers.map((el) => {
    const avatars = all('img[alt]', el).filter((img) => img.closest(triggerSelector) === el);
    if (el.matches('img[alt]')) avatars.push(el);
    const names = unique([
      el.getAttribute('data-username'),
      el.getAttribute('aria-label'),
      ...avatars.map((img) => img.getAttribute('alt')),
    ].map(cleanProfileName));
    if (names.length === 0 && !q(triggerSelector, el)) {
      const name = cleanProfileName(text(el));
      if (name) names.push(name);
    }
    // IDs belong to the trigger carrying them. A nested or sibling account
    // element needs its own matching name before its ID can identify a profile.
    const keys = unique(['data-user-id', 'data-profile-id'].map((attr) => el.getAttribute(attr)?.trim()));
    return { names, keys };
  });
  const menuHasLogout = menu
    ? all('a, button, [role="menuitem"]', menu).some((el) => /^log\s*out$/i.test(text(el)))
    : false;
  const menuUsernames = menu ? unique(all('a[href]', menu).map((a) => {
    if (!a.href || !URL.canParse(a.href)) return '';
    const url = new URL(a.href);
    if (url.origin !== location.origin) return '';
    const match = url.pathname.match(/^\/users\/([^/?#]+)(?:\/(?:following|collections))?\/?$/i);
    if (!match) return '';
    let segment = '';
    try {
      segment = decodeURIComponent(match[1]).trim();
    } catch {
      return '';
    }
    return /^(?:sign[_-]?in|login|sign[_-]?up|register)$/i.test(segment) ? '' : segment;
  })) : [];
  if (menuHasLogout && menuUsernames.length > 0) {
    profiles.push({ names: menuUsernames, keys: [] });
  }
  const observedNames = unique(profiles.flatMap(({ names }) => names));
  const observedKeys = unique(profiles.flatMap(({ keys }) => keys));
  const profileAmbiguous =
    observedNames.length > 1 ||
    observedKeys.length > 1 ||
    profiles.some(({ names, keys }) => keys.length > 0 && names.length === 0);

  const page = {
    signedOut,
    blocked,
    authenticated: (triggers.length > 0 || menuHasLogout) && !signedOut && !blocked,
    menuTrigger: menuTrigger && !signedOut && !blocked,
    profile: profileAmbiguous ? '' : (observedNames[0] || ''),
    profileKey: profileAmbiguous ? '' : (observedKeys[0] || ''),
    profileAmbiguous,
  };
  if (signedOut || blocked) return page;

  const parseContainer = (href) => {
    if (!href || !URL.canParse(href)) return null;
    const url = new URL(href);
    if (url.origin !== location.origin) return null;
    const match = url.pathname.match(/^\/(tv|movies)\/(\d+c)(?:-[^/?#]+)?\/?$/i);
    return match ? { kind: match[1].toLowerCase(), id: match[2].toLowerCase() } : null;
  };
  const parseVideo = (href) => {
    if (!href || !URL.canParse(href)) return null;
    const url = new URL(href);
    if (url.origin !== location.origin) return null;
    const match = url.pathname.match(/^\/videos\/(\d+v)(?:-[^/?#]+)?\/?$/i);
    return match ? match[1].toLowerCase() : null;
  };

  if (capability === 'watchlist' && /^\/watchlist\/?$/i.test(location.pathname)) {
    const grid = q('[data-testid="watchlist-grid"], [data-testid="watchlist-list"], [data-testid="watchlist-page"] [data-testid="content-grid-items"]');
    const cards = grid ? all('[data-testid="watchlist-card"], [data-testid="content-card"], [data-testid="content-row"], li', grid) : [];
    // A populated grid does not establish that lazy loading is complete.
    page.partial = cards.length > 0;
    page.rows = cards.map((card) => {
      const link = card.matches('a[href]') ? card : q('a[href]', card);
      const container = parseContainer(link?.href);
      const title = cleanTitle(
        text(q('[data-testid="card-title"], [data-testid="content-row-fallback-image"]', card)) ||
        link?.getAttribute('aria-label') ||
        q('img[alt]', card)?.getAttribute('alt') ||
        text(link),
      );
      return container && title ? {
        title,
        external_title_id: container.id,
        external_item_key: container.id,
      } : null;
    });
  }

  if (capability === 'progress' && /^\/continue-watching\/?$/i.test(location.pathname)) {
    const grid = q('[data-testid="continue-watching-grid"], [data-testid="continue-watching-list"], [data-testid="continue-watching-page"] [data-testid="content-grid-items"]');
    const cards = grid ? all('[data-testid="continue-watching-card"], [data-testid="content-card"], [data-testid="content-row"], li', grid) : [];
    page.rows = cards.map((card) => {
      const links = card.matches('a[href]') ? [card] : all('a[href]', card);
      const videoLink = links.find((a) => parseVideo(a.href));
      const containerLink = links.find((a) => parseContainer(a.href));
      const videoId = parseVideo(videoLink?.href);
      const container = parseContainer(containerLink?.href);
      const attrContainerId = (card.getAttribute('data-container-id') || '').trim().toLowerCase();
      const titleId = container?.id || (/^\d+c$/.test(attrContainerId) ? attrContainerId : '');
      const title = cleanTitle(
        text(q('[data-testid="card-title"], [data-testid="content-row-fallback-image"]', card)) ||
        containerLink?.getAttribute('aria-label') ||
        videoLink?.getAttribute('aria-label') ||
        q('img[alt]', card)?.getAttribute('alt') ||
        text(containerLink || videoLink),
      );
      if (!title || (!videoId && !titleId)) return null;

      const row = { title };
      if (titleId) row.external_title_id = titleId;
      if (videoId) row.external_episode_id = videoId;

      const epLabel = text(q('[data-testid="episode-label"]', card)) || text(card);
      const seMatch = epLabel.match(/\bS(\d+)\s*E(\d+)\b/i);
      const epOnlyMatch = !seMatch && epLabel.match(/\b(?:Episode|Ep\.?)\s*(\d+)\b/i);
      if (seMatch) {
        row.season_number = Number(seMatch[1]);
        row.episode_number = Number(seMatch[2]);
      } else if (epOnlyMatch) {
        row.season_number = 1;
        row.episode_number = Number(epOnlyMatch[1]);
      }

      const bar = q('[role="progressbar"][aria-valuenow]', card);
      const rawPct = bar?.getAttribute('aria-valuenow') ?? card.getAttribute('data-progress-percent');
      if (rawPct !== null && rawPct !== undefined && rawPct !== '') {
        const pct = Number(rawPct);
        if (Number.isFinite(pct) && pct >= 0 && pct <= 100) row.progress_percent = Math.round(pct);
      }

      const remText = text(q('[data-testid="remaining-time"]', card)) || text(card);
      const remMatch = remText.match(/\b(\d+)\s*m(?:in)?\s*left\b/i);
      if (remMatch) row.remaining_seconds = Number(remMatch[1]) * 60;

      return row;
    });
    if (!cards.length && q('[data-testid="continue-watching-page"] [data-testid="editable-grid-empty"]')) {
      page.empty = true;
    }
  }

  return page;
}
