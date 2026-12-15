import { beforeEach, describe, expect, it, vi } from 'vitest';
import { api, getAuthToken, setAuthToken } from './client';
import { mockScanResult } from '../test/fixtures';

describe('api client', () => {
  beforeEach(() => {
    sessionStorage.clear();
  });

  it('stores and clears the auth token in sessionStorage', () => {
    expect(getAuthToken()).toBe('');

    setAuthToken('secret-token-123');
    expect(getAuthToken()).toBe('secret-token-123');

    setAuthToken('');
    expect(getAuthToken()).toBe('');
  });

  it('attaches Bearer token and JSON headers when token is configured', async () => {
    setAuthToken('tok-abc');
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify(mockScanResult), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    const res = await api.scan();

    expect(res).toEqual(mockScanResult);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toMatch(/\/api\/scan$/);
    expect(init?.method).toBe('POST');
    expect(init?.headers).toMatchObject({
      'Content-Type': 'application/json',
      Authorization: 'Bearer tok-abc',
    });
  });

  it('omits Authorization header when no token is saved and sends target payloads', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(
      () => Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 })),
    );

    await api.analyze('traefik');
    await api.migrate('gateway-api', './out');
    await api.apply({ target: 'gateway-api', category: 'httproute', dryRun: true });
    await api.validate('traefik');

    expect(fetchMock).toHaveBeenCalledTimes(4);
    const [, analyzeInit] = fetchMock.mock.calls[0];
    expect((analyzeInit?.headers as Record<string, string>).Authorization).toBeUndefined();
    expect(analyzeInit?.body).toBe(JSON.stringify({ target: 'traefik' }));

    const [, migrateInit] = fetchMock.mock.calls[1];
    expect(migrateInit?.body).toBe(JSON.stringify({ target: 'gateway-api', outputDir: './out' }));

    const [, applyInit] = fetchMock.mock.calls[2];
    expect(applyInit?.body).toBe(JSON.stringify({ target: 'gateway-api', category: 'httproute', dryRun: true }));
  });

  it('surfaces JSON error field and falls back to statusText on non-JSON failure', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: 'Unauthorized request' }), { status: 401 }))
      .mockResolvedValueOnce(new Response('not-json', { status: 502, statusText: 'Bad Gateway' }));

    await expect(api.scan()).rejects.toThrow('Unauthorized request');
    await expect(api.scan()).rejects.toThrow('Bad Gateway');
  });

  it('downloads ZIP blobs and handles failed ZIP responses', async () => {
    setAuthToken('zip-token');
    const createObjURL = vi.fn().mockReturnValue('blob:mock-zip');
    const revokeObjURL = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createObjURL, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeObjURL, configurable: true });

    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response('zip-bytes', { status: 200 }),
    );

    await api.downloadZip('gateway-api');

    expect(createObjURL).toHaveBeenCalledTimes(1);
    expect(clickSpy).toHaveBeenCalledTimes(1);
    expect(revokeObjURL).toHaveBeenCalledWith('blob:mock-zip');

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ error: 'zip generation failed' }), { status: 500 }),
    );
    await expect(api.downloadZip('traefik')).rejects.toThrow('zip generation failed');
  });
});
