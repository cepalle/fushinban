// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import type React from 'react';
import { useState } from 'react';
import { afterEach, describe, expect, it } from 'vitest';
import { LanguageSelect } from '../components/LanguageSelect';
import {
  formatMessage,
  getLocale,
  initLocale,
  LOCALE_STORAGE_KEY,
  phrase,
  pickLocale,
  setLocale,
  show,
  t,
  useLocale,
} from './i18n';
import { Trans } from './Trans';

afterEach(async () => {
  cleanup();
  await act(() => setLocale('en'));
  localStorage.clear();
});

describe('pickLocale', () => {
  it('prefers the stored choice', () => {
    expect(pickLocale('en', ['fr-FR'])).toBe('en');
  });

  it('takes the first language of the browser it speaks', () => {
    expect(pickLocale(null, ['de-DE', 'fr-CA', 'en'])).toBe('fr');
    expect(pickLocale('xx', ['FR'])).toBe('fr');
  });

  it('falls back to English', () => {
    expect(pickLocale(null, ['de-DE'])).toBe('en');
    expect(pickLocale(null, [])).toBe('en');
  });
});

describe('formatMessage', () => {
  it('replaces each value, zero included', () => {
    expect(formatMessage('{a}/{b}/{a}', { a: 0, b: 'x' })).toBe('0/x/0');
  });

  it('shows nothing for an absent value, and keeps an unknown placeholder', () => {
    expect(formatMessage('[{a}{b}{c}] {d}', { a: null, b: undefined, c: false })).toBe('[] {d}');
  });

  it('does not read a value as a message', () => {
    expect(formatMessage('{a} {b}', { a: '{b}', b: '$&' })).toBe('{b} $&');
  });

  it('ignores names inherited from Object', () => {
    expect(formatMessage('{constructor}', {})).toBe('{constructor}');
  });
});

/** Stands for App: it holds a state and renders again when the language changes. */
const Page: React.FC = () => {
  useLocale();
  const [count, setCount] = useState(0);
  return (
    <>
      <button type="button" onClick={() => setCount(count + 1)}>
        {t('Refresh')}
      </button>
      <p>
        <Trans message="Source: {format}" values={{ format: <b>{count}</b> }} />
      </p>
      <LanguageSelect />
    </>
  );
};

describe('Changing the language', () => {
  it('translates the page, keeps its state and remembers the choice', async () => {
    render(<Page />);
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    fireEvent.change(screen.getByLabelText('Language'), { target: { value: 'fr' } });

    expect(await screen.findByRole('button', { name: 'Actualiser' })).toBeTruthy();
    expect(screen.getByText('1').tagName).toBe('B');
    expect(screen.getByLabelText('Langue')).toBeTruthy();
    expect(document.documentElement.lang).toBe('fr');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('fr');
  });

  it('translates a phrase when it is shown, and the phrases in it', async () => {
    const kept = phrase('Failed to toggle {feature}', { feature: phrase('Notifications') });
    expect(show(kept)).toBe('Failed to toggle Notifications');
    await act(() => setLocale('fr'));
    expect(show(kept)).toBe(t('Failed to toggle {feature}', { feature: t('Notifications') }));
    expect(show(kept)).not.toBe('Failed to toggle Notifications');
    expect(show('CRITICAL')).toBe('CRITICAL');
  });

  it('translates a list of phrases inside a phrase when shown', async () => {
    const kept = phrase('TTL overrides must be positive whole numbers (invalid: {fields}).', {
      fields: [phrase('Perfdata Days'), phrase('Audit Log Days')],
    });
    expect(show(kept)).toBe(
      'TTL overrides must be positive whole numbers (invalid: Perfdata Days, Audit Log Days).',
    );
    await act(() => setLocale('fr'));
    expect(show(kept)).toContain(t('Perfdata Days'));
    expect(show(kept)).toContain(t('Audit Log Days'));
    expect(show(kept)).not.toContain('Perfdata Days');
  });

  it('ends on the last language asked for', async () => {
    await act(() => Promise.all([setLocale('fr'), setLocale('en')]));
    expect(getLocale()).toBe('en');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('en');
  });

  it('starts in the stored language', async () => {
    localStorage.setItem(LOCALE_STORAGE_KEY, 'fr');
    await act(() => initLocale());
    expect(getLocale()).toBe('fr');
  });
});
