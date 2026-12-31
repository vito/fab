//! Answers Dagger when a push is asked for a credential (its
//! dagger.git.v1.GitHTTPAuth): a new token for that one push, so that the
//! password never leaves this process and the token goes to no log or cache.

use std::convert::Infallible;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use anyhow::Result;
use futures::future::BoxFuture;
use secrecy::ExposeSecret as _;
use tonic::{Request, Response, Status};

use crate::Host;

#[derive(Clone, PartialEq, prost::Message)]
struct Asked {
    #[prost(string, tag = "1")]
    url: String,
}

#[derive(Clone, PartialEq, prost::Message)]
struct Credential {
    #[prost(string, tag = "1")]
    username: String,
    #[prost(string, tag = "2")]
    password: String,
}

#[derive(Clone)]
struct Provider {
    host: Arc<Host>,
    /// The only repository it answers for.
    remote: Arc<str>,
}

impl Provider {
    async fn answer(self, url: String) -> Result<Credential, Status> {
        if url.trim_end_matches('/') != &*self.remote {
            eprintln!("asked for a credential for {url}, not {}", self.remote);
            return Err(Status::permission_denied("another repository"));
        }
        self.mint().await.map_err(|error| {
            eprintln!("{error:#}");
            Status::unauthenticated("no token")
        })
    }

    async fn mint(&self) -> Result<Credential> {
        let knot = reqwest::Url::parse(&self.remote)?;
        let client = self.host.login().await?;
        let token = client
            .current()
            .push_token(knot.origin().ascii_serialization())
            .expires_in(Duration::from_secs(300))
            .send()
            .await?;
        let _ = client.logout().await;
        Ok(Credential {
            username: "x-tangled-token".into(),
            password: token.token.expose_secret().into(),
        })
    }
}

impl tonic::server::NamedService for Provider {
    const NAME: &'static str = "dagger.git.v1.GitHTTPAuth";
}

impl tonic::server::UnaryService<Asked> for Provider {
    type Response = Credential;
    type Future = BoxFuture<'static, Result<Response<Credential>, Status>>;

    fn call(&mut self, request: Request<Asked>) -> Self::Future {
        let provider = self.clone();
        Box::pin(async move {
            let url = request.into_inner().url;
            provider.answer(url).await.map(Response::new)
        })
    }
}

impl<B> tower_service::Service<http::Request<B>> for Provider
where
    B: http_body::Body + Send + 'static,
    B::Error: Into<Box<dyn std::error::Error + Send + Sync>> + Send + 'static,
{
    type Response = http::Response<tonic::body::Body>;
    type Error = Infallible;
    type Future = BoxFuture<'static, Result<Self::Response, Infallible>>;

    fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
        Poll::Ready(Ok(()))
    }

    fn call(&mut self, request: http::Request<B>) -> Self::Future {
        let provider = self.clone();
        Box::pin(async move {
            if request.uri().path() != "/dagger.git.v1.GitHTTPAuth/GetGitCredential" {
                return Ok(Status::unimplemented("").into_http());
            }
            let mut grpc = tonic::server::Grpc::new(tonic_prost::ProstCodec::default());
            Ok(grpc.unary(provider, request).await)
        })
    }
}

pub async fn serve(host: Host, remote: String) -> Result<String> {
    let provider = Provider {
        host: Arc::new(host),
        remote: remote.into(),
    };
    tonic::transport::Server::builder()
        .add_service(provider)
        .serve(([0, 0, 0, 0], 9000).into())
        .await?;
    Ok(String::new())
}
