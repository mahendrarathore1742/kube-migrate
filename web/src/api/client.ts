import type { ScanResult, AnalysisReport, MigrateResponse, ValidationResult, ApplyRequest, ApplyResponse, Target } from '../types';

const BASE = import.meta.env.DEV ? 'http://localhost:8080' : '';
const TOKEN_KEY = 'kube_migrate_token';

export function getAuthToken(): string {
  try {
    return sessionStorage.getItem(TOKEN_KEY) || '';
  } catch {
    return '';
  }
}

export function setAuthToken(token: string): void {
  try {
    if (token) {
      sessionStorage.setItem(TOKEN_KEY, token);
    } else {
      sessionStorage.removeItem(TOKEN_KEY);
    }
  } catch {
    // Ignore storage failures in restricted contexts
  }
}

function authHeaders(): Record<string, string> {
  const token = getAuthToken();
  return token ? { Authorization: `Bearer ${token}` } : {};
}

async function fetchJSON<T>(url: string, opts?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    ...opts,
    headers: {
      'Content-Type': 'application/json',
      ...authHeaders(),
      ...(opts?.headers as Record<string, string> | undefined),
    },
  });
  if (!res.ok) {
    const body = await res.json().catch(() => ({ error: res.statusText }));
    throw new Error(body.error || res.statusText);
  }
  return res.json();
}

export const api = {
  scan(): Promise<ScanResult> {
    return fetchJSON<ScanResult>(`${BASE}/api/scan`, { method: 'POST' });
  },

  analyze(target: Target): Promise<AnalysisReport> {
    return fetchJSON<AnalysisReport>(`${BASE}/api/analyze`, {
      method: 'POST',
      body: JSON.stringify({ target }),
    });
  },

  migrate(target: Target, outputDir: string): Promise<MigrateResponse> {
    return fetchJSON<MigrateResponse>(`${BASE}/api/migrate`, {
      method: 'POST',
      body: JSON.stringify({ target, outputDir }),
    });
  },

  apply(req: ApplyRequest): Promise<ApplyResponse> {
    return fetchJSON<ApplyResponse>(`${BASE}/api/apply`, {
      method: 'POST',
      body: JSON.stringify(req),
    });
  },

  validate(target: Target): Promise<ValidationResult> {
    return fetchJSON<ValidationResult>(`${BASE}/api/validate`, {
      method: 'POST',
      body: JSON.stringify({ target }),
    });
  },

  downloadUrl(target: Target): string {
    return `${BASE}/api/download?target=${target}`;
  },

  async downloadZip(target: Target): Promise<void> {
    const res = await fetch(`${BASE}/api/download?target=${target}`, {
      headers: authHeaders(),
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(body.error || res.statusText);
    }
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `migration-${target}.zip`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
};
