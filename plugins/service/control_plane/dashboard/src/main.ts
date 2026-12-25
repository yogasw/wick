import { mount } from 'svelte';
import OwnerDashboard from './OwnerDashboard.svelte';
import './app.css';

const target = document.getElementById('app');
if (!target) throw new Error('Dashboard mount point not found');
mount(OwnerDashboard, { target });
