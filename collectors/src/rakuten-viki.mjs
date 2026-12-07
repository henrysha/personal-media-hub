export const provider = {
  home: 'https://www.viki.com/',
  targets: {
    progress: 'https://www.viki.com/continue-watching',
    watchlist: 'https://www.viki.com/watchlist',
  },
};

export function inspectPage({ capability }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const text = (el) => el?.textContent.trim() || '';
  const cleanTitle = (raw) => (raw || '').replace(/^View\s+/i, '').trim();

  const header = q('header, nav') || document;
  const hasLoginButton = all('button, a', header).some((el) =>
    /^(?:log\s*in|sign\s*in)$/i.test(el.getAttribute('aria-label')?.trim() || text(el)),
  );
  const signedOut =
    /\/(?:users\/)?(?:sign[_-]?in|login)(?:\/|$)/i.test(location.pathname) ||
    hasLoginButton ||
    !!q('input[type="password"]');
  const blocked = !!q('[data-testid="page-error"], #cf-challenge-running, form[action*="captcha"]');

  const triggers = all('[data-testid="user-menu-button"], [data-testid="account-menu-trigger"], [data-testid="user-avatar"]', header);
  const trigger = triggers[0] || null;
  const extractProfileName = (el) => {
    if (!el) return '';
    const candidate = (
      el.getAttribute('data-username') ||
      q('img[alt]', el)?.getAttribute('alt') ||
      el.getAttribute('aria-label') ||
      text(el)
    ).replace(/^(?:Account|Profile|User)\s+menu\s+(?:for\s+)?/i, '').trim();
    return /^(?:Account|Profile|User|User menu|Account menu)$/i.test(candidate) ? '' : candidate;
  };
  const extractProfileKey = (el) => (
    el?.getAttribute('data-user-id') ||
    el?.getAttribute('data-profile-id') ||
    q('[data-user-id]', el)?.getAttribute('data-user-id') ||
    ''
  ).trim();

  const observedNames = [...new Set(triggers.map(extractProfileName).filter(Boolean))];
  const observedKeys = [...new Set(triggers.map(extractProfileKey).filter(Boolean))];
  const imgAlt = trigger ? (q('img[alt]', trigger)?.getAttribute('alt')?.trim() || '') : '';
  const dataUsername = trigger?.getAttribute('data-username')?.trim() || '';
  const profileAmbiguous =
    observedNames.length > 1 ||
    observedKeys.length > 1 ||
    !!(imgAlt && dataUsername && imgAlt !== dataUsername);

  const page = {
    signedOut,
    blocked,
    authenticated: !!trigger && !signedOut && !blocked,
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
    const grid = q('[data-testid="watchlist-grid"], [data-testid="watchlist-list"]');
    const cards = grid ? all('[data-testid="watchlist-card"], [data-testid="content-card"], li', grid) : [];
    // A populated grid does not establish that lazy loading is complete.
    page.partial = cards.length > 0;
    page.rows = cards.map((card) => {
      const link = card.matches('a[href]') ? card : q('a[href]', card);
      const container = parseContainer(link?.href);
      const title = cleanTitle(
        text(q('[data-testid="card-title"]', card)) ||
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
    const grid = q('[data-testid="continue-watching-grid"], [data-testid="continue-watching-list"]');
    const cards = grid ? all('[data-testid="continue-watching-card"], [data-testid="content-card"], li', grid) : [];
    page.rows = cards.map((card) => {
      const links = card.matches('a[href]') ? [card] : all('a[href]', card);
      const videoLink = links.find((a) => parseVideo(a.href));
      const containerLink = links.find((a) => parseContainer(a.href));
      const videoId = parseVideo(videoLink?.href);
      const container = parseContainer(containerLink?.href);
      const attrContainerId = (card.getAttribute('data-container-id') || '').trim().toLowerCase();
      const titleId = container?.id || (/^\d+c$/.test(attrContainerId) ? attrContainerId : '');
      const title = cleanTitle(
        text(q('[data-testid="card-title"]', card)) ||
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
  }

  return page;
}
