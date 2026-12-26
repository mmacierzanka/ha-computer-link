#pragma once

#include <QNetworkRequest>

class QNetworkAccessManager;
class QObject;

// Set to true on requests that may retry via the elevated helper on Windows after 403.
inline constexpr auto AdminRequestAttribute = QNetworkRequest::User;

// Sends requests to the socket or pipe in FullLocalServerNameAttribute. Implemented by each platform.
QNetworkAccessManager *createAgentNetwork(QObject *parent);
