// SPDX-License-Identifier: Apache-2.0
// Placeholder for Uplink's web UI: it shares and exposes nothing.
export const init = async () => {};
export const get = async (name) => {
  throw new Error(`uplink: no module ${name}`);
};
