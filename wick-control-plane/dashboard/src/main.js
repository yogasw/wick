import { mount } from 'svelte';
import App from './App.svelte';
import OwnerDashboard from './OwnerDashboard.svelte';
import OwnerDatasetPreview from './OwnerDatasetPreview.svelte';
import './app.css';

const target = document.getElementById('app');
const mode = import.meta.env.VITE_MANAGEMENT_MODE;
if (mode === 'owner-readonly' || mode === 'owner-management') {
  mount(OwnerDashboard, { target, props: { allowRevoke: mode === 'owner-management' } });
} else if (mode === 'owner-preview') {
  mount(OwnerDatasetPreview, { target });
} else if (!mode || mode === 'demo') {
  mount(App, { target });
} else {
  const message = document.createElement('p');
  message.setAttribute('role', 'alert');
  message.textContent = 'Mode dashboard tidak dikenali. Periksa VITE_MANAGEMENT_MODE.';
  target.replaceChildren(message);
}
