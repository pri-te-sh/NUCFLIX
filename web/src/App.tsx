import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import { AppProvider, useApp } from './state';
import { AccountPage, Browse, Header, Home, MyList, Search } from './screens/Browse';
import { MovieDetail, SeriesDetail } from './screens/Detail';
import { Player } from './screens/Player';
import { Profiles } from './screens/Profiles';
import { SignIn } from './screens/SignIn';

export function App() {
  return (
    <BrowserRouter basename="/app">
      <AppProvider>
        <Gate />
      </AppProvider>
    </BrowserRouter>
  );
}

function Gate() {
  const app = useApp();
  switch (app.phase) {
    case 'loading':
      return <div className="center"><div className="brand big">NUCFLIX</div><div className="spinner" /></div>;
    case 'signin':
      return <SignIn />;
    case 'profiles':
      return <Profiles />;
    case 'lines':
      return (
        <div className="who">
          <h1>Which IPTV line?</h1>
          <div className="line-list">{app.lines.map(l => <button key={l.id} className="btn" onClick={() => app.pickLine(l)}>{l.name}</button>)}</div>
        </div>
      );
    case 'connecting':
      return <div className="center"><div className="brand big">NUCFLIX</div><div className="spinner" /><p className="muted">Connecting to the home proxy…</p></div>;
    case 'proxy-error':
      return (
        <div className="center">
          <div className="brand big">NUCFLIX</div>
          <p className="err wide">{app.error}</p>
          <div className="row-btns"><button className="btn primary" onClick={app.retryProxy}>Try again</button><button className="btn" onClick={app.switchProfile}>Switch profile</button></div>
        </div>
      );
  }
  return (
    <Routes>
      <Route path="/watch/movie/:id" element={<Player kind="movie" />} />
      <Route path="/watch/episode/:series/:ep" element={<Player kind="episode" />} />
      <Route path="/watch/live/:id" element={<Player kind="live" />} />
      <Route path="*" element={<Shell />} />
    </Routes>
  );
}

function Shell() {
  return (
    <>
      <Header />
      <Routes>
        <Route path="/" element={<Home />} />
        <Route path="/movies/:cat?" element={<Browse kind="movie" />} />
        <Route path="/series/:cat?" element={<Browse kind="series" />} />
        <Route path="/live/:cat?" element={<Browse kind="live" />} />
        <Route path="/movie/:id" element={<MovieDetail />} />
        <Route path="/show/:id" element={<SeriesDetail />} />
        <Route path="/search" element={<Search />} />
        <Route path="/list" element={<MyList />} />
        <Route path="/account" element={<AccountPage />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Routes>
    </>
  );
}
