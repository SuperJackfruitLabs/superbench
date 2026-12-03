import '@superjackfruitlabs/vibekit-ui/fonts.css';
import '@superjackfruitlabs/vibekit-ui/vibekit.css';
import './app.css';
import { mount } from 'svelte';
import App from './App.svelte';
import { applyAppearance, loadAppearance } from './lib/appearance';

applyAppearance(loadAppearance());
mount(App, { target: document.getElementById('app')! });
