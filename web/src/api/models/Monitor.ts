/* generated using openapi-typescript-codegen -- do not edit */
/* istanbul ignore file */
/* tslint:disable */
/* eslint-disable */
import type { ActiveMonitor } from './ActiveMonitor';
import type { MonitorCapabilities } from './MonitorCapabilities';
import type { MonitorMode } from './MonitorMode';
import type { MonitorTVState } from './MonitorTVState';
import type { TVConn } from './TVConn';
export type Monitor = {
    edid: string;
    port: string;
    name: string;
    manufacturer: string;
    active?: ActiveMonitor;
    friendly_name?: string;
    /**
     * ddc | i2c | tv | none
     */
    control_backend?: string;
    /**
     * current 0-100, -1 if unknown
     */
    brightness?: number;
    capabilities?: MonitorCapabilities;
    visibility?: Record<string, boolean>;
    tv?: TVConn;
    tv_state?: MonitorTVState;
    /**
     * Display modes the monitor supports (connected monitors only), for the layout editor.
     */
    modes?: Array<MonitorMode>;
};

