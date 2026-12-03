// What every page shares: who is signed in, and whether the last data call
// said "no access" (a 404) or "signed out" (a 401 with its sign-in path).
export const session = $state({ principal: '', noAccess: false, signIn: '' });
