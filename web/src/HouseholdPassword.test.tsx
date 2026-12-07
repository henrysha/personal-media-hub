import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken, setCSRFToken } from './api/client';
import { HouseholdPasswordCard } from './components/HouseholdPasswordCard';

function jsonResponse(body: unknown, status = 200, headers?: Record<string, string>) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

describe('HouseholdPasswordCard', () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
  });

  it('validates empty, short, and mismatched passwords client-side without calling the API', async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);

    render(<HouseholdPasswordCard />);

    const currentInput = screen.getByLabelText('Current password') as HTMLInputElement;
    const newInput = screen.getByLabelText('New password') as HTMLInputElement;
    const confirmInput = screen.getByLabelText('Confirm new password') as HTMLInputElement;
    const submitBtn = screen.getByRole('button', { name: 'Update password' });

    expect(currentInput.getAttribute('autocomplete')).toBe('current-password');
    expect(newInput.getAttribute('autocomplete')).toBe('new-password');
    expect(confirmInput.getAttribute('autocomplete')).toBe('new-password');

    // Empty current password
    fireEvent.click(submitBtn);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Please enter your current household password.',
    );

    // Short new password (< 8 chars)
    fireEvent.change(currentInput, { target: { value: 'old-password-1' } });
    fireEvent.change(newInput, { target: { value: 'short' } });
    fireEvent.change(confirmInput, { target: { value: 'short' } });
    fireEvent.click(submitBtn);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'New password must be at least 8 characters.',
    );

    // Mismatched confirmation
    fireEvent.change(newInput, { target: { value: 'new-valid-password-1' } });
    fireEvent.change(confirmInput, { target: { value: 'different-password-1' } });
    fireEvent.click(submitBtn);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'New password and confirmation do not match.',
    );

    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('shows loading state, sends CSRF token, clears inputs, and shows success on 200', async () => {
    setCSRFToken('csrf-settings-token');

    let resolveFetch!: (res: Response) => void;
    const fetchMock = vi.fn(
      (_input: RequestInfo | URL, _init?: RequestInit) =>
        new Promise<Response>((resolve) => {
          resolveFetch = resolve;
        }),
    );
    vi.stubGlobal('fetch', fetchMock);

    render(<HouseholdPasswordCard />);

    const currentInput = screen.getByLabelText('Current password') as HTMLInputElement;
    const newInput = screen.getByLabelText('New password') as HTMLInputElement;
    const confirmInput = screen.getByLabelText('Confirm new password') as HTMLInputElement;
    const submitBtn = screen.getByRole('button', { name: 'Update password' });

    fireEvent.change(currentInput, { target: { value: 'old-password-2026' } });
    fireEvent.change(newInput, { target: { value: 'new-password-2026!' } });
    fireEvent.change(confirmInput, { target: { value: 'new-password-2026!' } });
    fireEvent.click(submitBtn);

    // Loading / disabled state while in flight
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Updating password/i })).toBeDisabled();
    });
    expect(currentInput).toBeDisabled();
    expect(newInput).toBeDisabled();
    expect(confirmInput).toBeDisabled();

    // Verify request payload & CSRF header
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toBe('/api/auth/password');
    expect(init?.method).toBe('POST');
    expect((init?.headers as Record<string, string>)['X-CSRF-Token']).toBe(
      'csrf-settings-token',
    );
    expect(JSON.parse(String(init?.body))).toEqual({
      current_password: 'old-password-2026',
      new_password: 'new-password-2026!',
    });

    resolveFetch(jsonResponse({ password_changed: true }, 200));

    expect(await screen.findByRole('status')).toHaveTextContent(
      /Household password updated/i,
    );
    expect(currentInput.value).toBe('');
    expect(newInput.value).toBe('');
    expect(confirmInput.value).toBe('');
    expect(screen.getByRole('button', { name: 'Update password' })).toBeEnabled();
  });

  it('displays inline error feedback on 400 wrong password and 429 rate limit', async () => {
    setCSRFToken('csrf-settings-token');
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse({ detail: 'current household password is incorrect' }, 400),
      )
      .mockResolvedValueOnce(
        jsonResponse(
          { detail: 'too many password change attempts' },
          429,
          { 'Retry-After': '45' },
        ),
      );
    vi.stubGlobal('fetch', fetchMock);

    render(<HouseholdPasswordCard />);

    fireEvent.change(screen.getByLabelText('Current password'), {
      target: { value: 'wrong-password' },
    });
    fireEvent.change(screen.getByLabelText('New password'), {
      target: { value: 'new-password-2026!' },
    });
    fireEvent.change(screen.getByLabelText('Confirm new password'), {
      target: { value: 'new-password-2026!' },
    });

    fireEvent.click(screen.getByRole('button', { name: 'Update password' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'current household password is incorrect',
    );

    fireEvent.click(screen.getByRole('button', { name: 'Update password' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /Too many password change attempts.*45s/i,
    );
  });
});
