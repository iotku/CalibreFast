/**
 * HTTP status codes returned by a reverse proxy or tunnel (Nginx, Caddy,
 * Cloudflare / cloudflared) when CalibreFast itself can't be reached:
 *   - 502–504: standard gateway / unavailable / timeout
 *   - 520–530: Cloudflare origin errors (521 server down, 522/524 timeouts,
 *     523 origin unreachable, 530 Origin DNS / Tunnel Error 1033, etc.)
 *
 * Excludes 500 (an error from CalibreFast itself) and 4xx.
 */
export function isServerDownStatus(status: number): boolean {
    return (status >= 502 && status <= 504) || (status >= 520 && status <= 530);
}
