async function collect(input, browser) {
  const target = provider.targets[input?.capability];
  const fallback = target || provider.home;
  const result = (snapshot, url, reason) => collectionResult(snapshot, input, url, fallback, new Date().toISOString(), reason);
  if (!target || !Number.isSafeInteger(input.timeoutMs) || input.timeoutMs < 1) {
    return result({}, fallback, 'invalid_collect_input');
  }
  let end = Date.now() + input.timeoutMs;
  let identity = input;
  const inspectArgs = { capability: input.capability, profileOptions: provider.profileOptions };

  let tab;
  let url = fallback;
  let snapshot = {};
  let output;
  let timer;
  let deadline = new Promise((resolve) => { timer = browser.delay(input.timeoutMs, resolve); });
  const expired = Symbol('expired');
  const remaining = () => {
    const ms = end - Date.now();
    if (ms < 1) throw expired;
    return ms;
  };
  const bounded = async (run) => {
    const ms = remaining();
    const value = await Promise.race([run(ms), deadline.then(() => expired)]);
    if (value === expired) throw expired;
    remaining();
    return value;
  };
  const trusted = (raw) => {
    const destination = new URL(raw);
    return destination.origin === new URL(provider.home).origin && !destination.username && !destination.password;
  };
  const isTransientNavError = (err) => {
    if (!err || err === expired) return false;
    const msg = String(err?.message || err);
    return /ERR_NETWORK_CHANGED|ERR_ABORTED|ERR_CONNECTION_RESET|ERR_CONNECTION_CLOSED|ERR_HTTP2_PROTOCOL_ERROR|execution context was destroyed|cannot find context with specified id|inspected target navigated|navigation interrupted|frame was detached/i.test(msg);
  };
  const goto = async (destination) => {
    if (!trusted(destination)) throw Error('unexpected navigation target');
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        await bounded((timeout) => tab.goto(destination, { waitUntil: 'domcontentloaded', timeout }));
        return;
      } catch (err) {
        if (attempt < 2 && isTransientNavError(err)) {
          await bounded(() => browser.sleep(500));
          continue;
        }
        throw err;
      }
    }
  };
  let verifiedHomeProfile = null;
  let selectedProfile = null;
  const inspect = async () => {
    let inspectedURL, inspectedPage;
    for (let attempt = 0; attempt < 4; attempt++) {
      try {
        inspectedURL = await bounded(async () => tab.url());
        inspectedPage = await bounded(() => tab.evaluate(inspectPage, inspectArgs));
        break;
      } catch (err) {
        if (attempt < 3 && isTransientNavError(err)) {
          await bounded(() => browser.sleep(250));
          continue;
        }
        throw err;
      }
    }
    url = inspectedURL;
    snapshot = inspectedPage;
    // If we clicked a profile option with a durable GUID and the resulting
    // authenticated page confirms the same display name without exposing the
    // active profile's GUID on the header trigger, carry forward that GUID.
    if (selectedProfile && selectedProfile.key && !snapshot.gate && snapshot.authenticated &&
        sameProfileName(snapshot.profile, selectedProfile.name) && !snapshot.profileAmbiguous && !snapshot.profileKey) {
      snapshot.profileKey = selectedProfile.key;
    }
    // Subpages like Netflix /settings/viewed render no profile switcher menu or
    // durable GUID, only the active profile's display name. If we already verified
    // the full roster and durable key on provider.home and the subpage confirms the
    // exact same display name, carry forward the verified roster & key.
    if (verifiedHomeProfile && snapshot.noProfileMenu && snapshot.authenticated &&
        sameProfileName(snapshot.profile, verifiedHomeProfile.name) && !snapshot.profileAmbiguous) {
      snapshot.profileRoster = true;
      if (!snapshot.profileKey && verifiedHomeProfile.key) snapshot.profileKey = verifiedHomeProfile.key;
    }
    return snapshot;
  };
  const pause = () => bounded(() => browser.sleep(200));
  const waitFor = async (ready, patience = 5000) => {
    const settle = Math.min(end, Date.now() + patience);
    do {
      await inspect();
      if (snapshot.signedOut || snapshot.blocked || !trusted(url) || ready(snapshot) || Date.now() >= settle) return;
      await pause();
    } while (true);
  };
  const click = (locator) => bounded((timeout) => locator.click({ timeout }));
  const requireRoster = !!provider.profileOptions;
  const identityIssue = (page) => profileIssue(page, identity, requireRoster);
  const profileReady = (page) => page.authenticated && !identityIssue(page);
  const usable = () => !snapshot.signedOut && !snapshot.blocked && trusted(url);
  const inspectProfileMenu = async () => {
    if (!usable() || !provider.profileMenu || snapshot.gate ||
        (requireRoster ? snapshot.profileRoster : snapshot.authenticated)) return;
    const menu = tab.locator(provider.profileMenu);
    if (await bounded(() => menu.isVisible())) {
      await click(menu);
      await waitFor((page) => requireRoster ? page.profileRoster : page.authenticated, 3000);
    }
  };

  async function selectProfile() {
    await waitFor((page) => page.authenticated || page.gate || provider.openMenuForAuth && (!!page.profile || !!page.menuTrigger), 15000);
    await inspectProfileMenu();
    if (!usable() || !requireRoster || profileReady(snapshot)) return;
    const issue = identityIssue(snapshot);
    if (issue === 'ambiguous_profile' || issue === 'target_profile_locked' || issue === 'target_profile_not_found') return;
    if (issue === 'profile_identity_mismatch' && !normalizeProfileName(input.target_profile_name)) return;
    const name = targetName(input);
    const key = trimProfileName(input.provider_profile_key);
    const durableKey = (option) => option.key ? 'id:' + option.key : '';
    const candidates = (snapshot.options || []).filter((option) =>
      (name && sameProfileName(option.name, name) || !name && key && durableKey(option) === key) &&
      (!key || key.startsWith('name:') || durableKey(option) === key));
    if (candidates.length !== 1 || candidates[0].locked) return;
    let [candidate] = candidates;
    if (provider.atomicProfileSelection) {
      const selection = await bounded(() => tab.evaluate(inspectPage, {
        ...inspectArgs,
        profileSelection: { name, key: candidate.key, origin: new URL(provider.home).origin },
      }));
      if (!selection.clicked) return selection.reason;
      candidate = selection;
    } else {
      await click(tab.locator(provider.profileOptions).nth(candidate.index));
    }
    if (candidate.key) {
      if (!key) identity = { ...input, provider_profile_key: durableKey(candidate), profileName: candidate.name };
      selectedProfile = { name: candidate.name, key: candidate.key };
    }
    await waitFor((page) => !page.gate && page.authenticated && (!name || sameProfileName(page.profile, name)));
    await inspectProfileMenu();
  }

  async function paginate() {
    if ((!provider.more && !provider.scroll) || !snapshot.more ||
        !snapshot.rows?.length || snapshot.rows.length >= maxItems(input)) return;
    // Stop pagination early enough to close the tab and return the verified
    // pages even if a browser call stalls on the final page.
    end -= Math.min(8000, Math.floor(input.timeoutMs / 4));
    const paginationBudget = end - Date.now();
    if (paginationBudget < 1) return;
    if (timer !== undefined) browser.cancelDelay(timer);
    deadline = new Promise((resolve) => { timer = browser.delay(paginationBudget, resolve); });
    // Compare the actual rows after each append. An unchanged page with a
    // remaining control stays partial. Never turn a stalled load into removals.
    while (snapshot.more && snapshot.rows.length < maxItems(input)) {
      const verifiedSnapshot = snapshot;
      const verifiedURL = url;
      const priorLength = snapshot.rows.length;
      const prior = JSON.stringify(snapshot.rows);
      const control = tab.locator(provider.more || provider.scroll).first();
      try {
        if (!(await bounded(() => control.isVisible()))) return;
        if (provider.more) await click(control);
        else await bounded((timeout) => control.scrollIntoViewIfNeeded({ timeout }));
        await waitFor((page) => !page.more || JSON.stringify(page.rows) !== prior, 2000);
      } catch (err) {
        if (err !== expired) throw err;
        snapshot = verifiedSnapshot;
        url = verifiedURL;
        return;
      }
      if (snapshot.signedOut || snapshot.blocked || !trusted(url) || !profileReady(snapshot) ||
          !snapshot.rows?.length || JSON.stringify(snapshot.rows) === prior) return;
      // Verified pagination is append-only. A replaced/virtualized grid is
      // incomplete even if its pagination control disappears.
      if (JSON.stringify(snapshot.rows.slice(0, priorLength)) !== prior) {
        snapshot.partial = true;
        return;
      }
    }
  }

  try {
    // Own the tab handle before starting bounded navigation. Racing the open
    // itself could lose the handle and leave a late-opening tab behind.
    tab = await browser.openTab('about:blank');
    remaining();
    const needsHome = provider.profileOptions || provider.scroll;
    await goto(needsHome ? provider.home : target);
    const selectionIssue = await selectProfile();
    if (!selectionIssue && profileReady(snapshot) && trusted(url) && !snapshot.signedOut && !snapshot.blocked) {
      verifiedHomeProfile = { name: normalizeProfileName(snapshot.profile), key: snapshot.profileKey?.trim() || '' };
      identity = { ...input, profileName: snapshot.profile,
        provider_profile_key: observedProfileKey(snapshot, identity) };
      const destination = provider.scroll && input.capability === 'watchlist' ? snapshot.watchlistURL : target;
      if (needsHome && destination && destination !== provider.home && url !== destination &&
          !snapshot.rows?.length && !snapshot.empty) {
        await goto(destination);
        await waitFor((page) => page.authenticated);
        await inspectProfileMenu();
      }
      await waitFor((page) => page.empty || page.rows?.length, 10000);
      if (profileReady(snapshot) && trusted(url)) await paginate();
    }
    output = result(snapshot, url, !trusted(url) ? 'unexpected_provider_origin' :
      selectionIssue || (snapshot.authenticated || snapshot.gate ? identityIssue(snapshot) || undefined : undefined));
  } catch (err) {
    output = result(snapshot, url, err === expired ? 'collector_deadline_exceeded' : 'browser_operation_failed');
  } finally {
    if (timer !== undefined) browser.cancelDelay(timer);
    if (tab) {
      try {
        await browser.closeTab(tab);
      } catch {
        output = result({}, url, 'tab_cleanup_failed');
      }
    }
  }
  return output;
}

// The Go preamble decodes strict Base64 JSON in the REPL sandbox.
const output = await collect(COLLECT_INPUT, {
  openTab, closeTab, sleep,
  delay: (ms, callback) => typeof setTimeout === 'function' ? setTimeout(callback, ms) :
    void sleep(ms).then(callback),
  cancelDelay: (timer) => clearTimeout(timer),
});
console.log('MEDIAHUB_RESULT:' + JSON.stringify(output));
