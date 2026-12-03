import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import { json } from 'node:stream/consumers';

import { Pool } from 'pg';

import { handlePaymentEvent as handleInOneTransaction } from './fixed.ts';
import { handlePaymentEvent as handleStepByStep } from './broken.ts';
import { isPaymentEvent } from './payment-event.ts';

const HOST = '127.0.0.1';
const PORT = 8001;

const handlePaymentEvent = process.argv[2] === 'fixed' ? handleInOneTransaction : handleStepByStep;
const pool = new Pool({ connectionString: process.env['DATABASE_URL'] });

async function answerRequest(request: IncomingMessage, response: ServerResponse): Promise<void> {
    if (request.method !== 'POST') {
        response.writeHead(204).end();
        return;
    }

    const event = await json(request);

    if (!isPaymentEvent(event)) {
        response.writeHead(400).end();
        return;
    }

    await handlePaymentEvent(pool, event);
    response.writeHead(204).end();
}

createServer((request, response) => {
    answerRequest(request, response).catch((error: unknown) => {
        console.error(error);
        response.writeHead(500).end();
    });
}).listen(PORT, HOST);
