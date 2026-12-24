#include "agentnetwork.h"

#include <QNetworkAccessManager>

QNetworkAccessManager *createAgentNetwork(QObject *parent)
{
    return new QNetworkAccessManager(parent);
}
