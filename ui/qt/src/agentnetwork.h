#pragma once

class QNetworkAccessManager;
class QObject;

// Sends requests to the socket or pipe in FullLocalServerNameAttribute. Implemented by each platform.
QNetworkAccessManager *createAgentNetwork(QObject *parent);
